---
paths:
  - "internal/admin/**"
  - "internal/upload/**"
  - "internal/trash/**"
  - "cmd/bridge/status*.go"
---
# Admin console and the web player

The console's pages, static JavaScript and CSS, its JSON API and its guards, the web player, uploads and the trash.

Moved verbatim from CLAUDE.md on 2026-10-18, under the section titles it had there, so a code comment citing "CLAUDE.md <title>" or "under **<section>**" means an entry here. The record behind each rule is in the engineering log, `ops/engineering-log.md` and `ops/engineering-log/`: grep both by symbol, file or PR number before changing anything a rule names.

## Admin console and the web player

- **A cross-origin admin refusal must reach the operator as the server's
  typed message, never a bare "403 Forbidden".** `csrfGuard` (and the SSE
  Origin gate) answer with JSON `error: cross_origin` via
  `writeCrossOriginRefusal`; `errorFromResponse` prefers `j.message` and
  exposes `e.code`. In loopback mode that message names the admin
  listener's host and port — never the page URL's — and an equal-port SSH
  tunnel example (`[::1]` when bound there; empty/unspecified host falls
  back to `127.0.0.1`), and on the home-network socket that socket's own
  URL (B989). **Don't widen `originMatchesLoopbackMode` to admit
  another local port** (B193 / B471); fix the tunnel instead.
- **A page the home-network socket served (B989) says what its plain HTTP costs: the pairing dialog warns before Generate token, Rotate's confirmation before its request, each pointing at the bridge's own machine or an SSH tunnel, and the upload page says its chunks are checked for length only, no SubtleCrypto running there; the page knows its socket from its data (`pageSocket`), never from `isSecureContext`** (the posture's rules are `auth-tls.md`'s). `TestThePairingDialogWarnsBeforeGenerateOnTheLANSocket`, `TestARotationOnTheLANSocketWarnsBeforeItIsSent` and `TestTheUploadPageSaysChunksAreCheckedForLengthOnly` pin it.
- **The cert tiles grade and PHRASE from one number.** #952 gave all three
  one ladder (`certExpiryBadge`, which returns `expired` for `left <= 0`)
  and left each tile's wording alone — wording written against the
  PREVIOUS ladder, which had no expired arm — so two of them clamped with
  `Math.max(0, …)` and an expired certificate rendered `expired · expires
  in 0 days`. The self-signed tile reached the same place from the other
  side, displaying the `daysUntilExpiry` sentinel `Inspect` forces
  NEGATIVE past NotAfter as `(-40 days)`. `certValidityText` is the
  sibling of that one ladder and derives from the same signed `left`.
  **"Today" is a CALENDAR question**, not a 24-hour one: a duration test
  called an expiry at 00:30 tomorrow "expires today" beside a date saying
  otherwise. `now` comes from the caller's own `left` rather than a second
  clock read, so the badge and the phrase cannot drift and a test can
  drive any instant. The Go suite cannot run it, so the guard is
  structural — it requires the calendar comparison to be present. (#962)
- **…and so is the COUNT after it** (#971). #962 gave "today" the calendar
  and left the days on `Math.round(Math.abs(left)/86_400_000)`. All three
  tiles print that beside `toLocaleDateString()`, and a rounded duration
  disagrees with the date in BOTH directions: 47 h from 00:30 read "in 2
  days" beside TOMORROW, 25.5 h from 23:30 read "in 1 day" beside the day
  after. `Date.UTC` over the local Y/M/D is DST-safe for the reason the
  same-day test is, and the `Math.max(1, …)` clamp the duration form needed
  becomes unreachable — keeping it would only suggest the arithmetic can
  produce a zero. `left` carries the TENSE, never the count, and the
  structural guard now says so: it rejects any expression dividing `left` by
  a day, because requiring the Y/M/D getters to appear SOMEWHERE was
  satisfied by `Math.round` and passed throughout.


- **The catalog is computed, not stored.** Album identity is
  `dupes.AlbumIDOf(dupes.Resolve(row))` — the same value the iOS client computes
  — so the browser's partition equals the phone's by construction. **Don't add
  album/artist columns "for speed"**: genres and composers are multi-value axes
  with fold rules SQL can't express, so the Go pass is required either way.
  Invalidation is LAZY (an epoch bump; the next reader rebuilds) — that IS the
  debounce, because an eager rebuild re-folds the library on every watcher event
  during a bulk import.
- **An album is a SET of tracks, never a path prefix.** `FolderPath` is the
  common directory, and on a real library ~8% of albums share one — so a prefix
  submit enqueues every neighbour and a prefix delete reclaims their sidecars. A
  single track is the mirror image: the subtree pattern matches strict
  DESCENDANTS, so a file path projects zero rows. Identity scopes travel as IDs
  and are expanded server-side.
- **A present-but-EMPTY scope must never read as an ABSENT one** — absence means
  the folder form, and an empty folder path means everything. `{"albumIds": []}`
  would upscale the whole library.
- **The browser MIME table is NOT the DLNA one** (`audio/x-flac` is right for
  hardware renderers and unplayable in browsers). Playability reports FACTS
  (`universal` / `engine-dependent` / `none`), never a verdict — `canPlayType`
  answers `""` for codecs an engine can actually decode.
- **`//go:embed static/[^.]*` skips `.`/`_`-prefixed names inside matched
  subdirectories** — a `_util.js` compiles, embeds nothing, and 404s only in a
  release build. Don't "fix" it with `all:static` (that ships `.DS_Store`), and
  don't take the glob back to `static/*`, whose `*` matched a top-level dot
  name (the embed bullet under **Build, CI, and test discipline**, #1006).
  `/static/` must force Content-Type + `nosniff` (module scripts are MIME-checked
  and hard-fail; Windows serves `.js` as `text/plain` from the registry) and
  `no-cache` (a `?v=` busts only the entry module — relative import specifiers
  don't inherit the query).
- **Partial-boost works only because the `<audio>` element and now-playing bar
  are parented to `<body>`, outside `<main>`.** Every page's init registers
  document/window listeners scoped to an `AbortController` aborted before the
  next page's init; `boostSwap` claims a generation up front and discards a
  superseded response; the post-render scroll restore is generation-guarded
  (the stale offset lands LAST, measured, not first). `PLAYER_HEADS`,
  `playerRoutes` and boot.js's route table are a three-way parity contract, each
  pair pinned.
- **`boot();` must be the last statement in `boot.js`** — it reaches most of the
  module, so a call near the top puts every later `const`/`let` in the temporal
  dead zone. This emptied the whole player twice with no failing test and no
  symptom but a console `ReferenceError`.
- **A settings control that renders but isn't in the PATCH allowlist saves
  nothing while the page still says "Saved."** — worse than not offering it. The
  same class covers apply-semantics stated in three places (badge, hint prose,
  server report); each surface is walked from its own side, because a test that
  walks one proves nothing about the others.
- **`.small` had no rule in either stylesheet for months**, and `.hint.warn` /
  `.error` were inert class combinations — everything asking to recede rendered
  at body size. A test connects emitted classes to rules and records which are
  BORROWED from app.css. **Strip CSS comments before scanning**: this repo's
  commentary names the classes it discusses.
- **player.css must not style operator classes**, and a bare class rule there
  hijacks anything app.css qualifies with an element (a bare `.rows` collapsed
  every operator table).
- **Deleting scattered CSS or JS needs a selector-set / declaration-aware diff**,
  not a brace or docblock scan. A comment containing a literal `{` swallowed the
  global `[hidden]` rule; a cut ending at "the next `function`" swallowed five
  unrelated functions; and `/*` inside a `//` JS comment opened a fake block
  comment that hid 46 KB of app.js from a guard test.
- **Dynamically-composed class names (`class="status-${x}"`) are not dead
  because no literal exists.** Check composition before deleting.
- **`/api/jobs` is guarded in BOTH directions, down to the LEAF.** → History-rules-admin-console.md
- **`/api/stats` is guarded in both directions too, and there "read" means the
  console OR `bridge status`.** Unlike `/api/jobs` this payload has a SECOND
  consumer — `cmd/bridge/status.go` decodes it into a `map[string]any` and
  prints ten fields — so an app.js-only sweep reports seven false positives, and
  a missing KEY there is nil, formats to `""`, and silently drops a line from
  `bridge status` (`TestBridgeStatusOnlyReadsRealStatsFields`, by AST: the
  subject is a string literal, which this repo's comment strippers blank). **A
  `bridge status --json` dump does NOT count as a read** — it passes the whole
  decoded map through verbatim, so it would exonerate every field, which is the
  same as having no guard. Four had no reader at all: `tracksUnreadable` (the
  one query in `readStatsDBPart` run for a single field — a SELECT per snapshot
  for nobody, #947's own addition, now the dashboard's alarm row, hidden at zero
  and pointing at the Jobs list built from the same predicate), plus three
  duplicates now GONE rather than exempted — `startedAt` (`uptimeSec` on the
  same payload), `dbBytes` (an `os.Stat` per snapshot for what
  `/api/diagnostics` serves) and `upnpRoutedTracks` (the COUNT is earned,
  `trackSourceCounts` hands it to `/api/sources`; the scalar was
  `sources.routedTotal` one payload over). **No exemption list, on purpose** —
  it is the frictionless way to put a fifth one back, which is the failure the
  jobs guard exists for. `statsResponse` is FLAT, so the recursion question does
  not arise, and that is ASSERTED rather than assumed so a future NON-SCALAR
  field forces the decision — an allowlist of scalar kinds plus `time.Time`,
  not a list of the shapes to reject, because a map or a slice marshals nested
  leaves exactly as a struct does and `reads` counts every PREFIX of a path.
  The JS root is scoped to ONE function: `applyStats`'s
  parameter is `s` and app.js has seven one-argument functions whose parameter
  is `s`, so an unscoped root is a false PASS. (#948)
- **An SSE list handler needs an explicit empty-list teardown branch.** A restart
  wipes the in-memory pairing store, so the next snapshot is `[]`, and
  `applyPairing([])` must clear the optimistic-action latch and hide the panel —
  otherwise a stale latch entry is inherited by whatever new request lands in the
  same id slot. The snapshot must marshal as `[]`, not `null`, for the array
  check to reach that branch.
- **The SSE stream byte-diff-suppresses per CONNECTION**, so a freshly-injected
  tile gets nothing until a value changes — recycle the EventSource after a swap
  to force a full snapshot. Anything monotonic (uptime) must be zeroed in the
  SSE DTO (`statsResponse` has a dedicated SSE wrapper for exactly this) or it
  poisons the diff every tick — and never add a server-computed `elapsedSec`. Expensive snapshots go behind a TTL
  + singleflight and never on a fast tick; a busy/idle gate needs a latch to fire
  one final frame.
- **Refresh on the pool's DONE+FAILED counters, not a busy→idle edge** — a short
  batch starts and finishes between two frames, so the edge never fires.
- **A back link is navigation and does not belong in an action row**; a heading
  takes slack with an auto margin, not a `justify-content` flip (a page-scoped
  `.panel-head` selector silently outranks a two-class `:has()`).
- **`.sr-only` is `position: absolute`** — inside a horizontally-scrolling
  container it escapes the clip and extends the document's scroll width.
- **Icon presentation lives on the `<use>` host, not the sprite's source `<g>`**
  (a CSS rule matching the original element does not cross the shadow boundary;
  inheritance does), and `viewBox` is an HTML attribute, not a CSS property.
- **A badge inside a link must carry no `aria-label`** — accname replaces the
  subtree with it, dropping the live count the badge exists to say.
- **Whole-library destructive actions live behind a typed exact phrase** (never
  prefix or case-fold), re-checked in the handler rather than trusting
  `disabled`.
- **`WriteTimeout` stays UNSET on the admin server** (long synchronous endpoints
  and SSE); the upload path rolls the READ deadline forward on elapsed time, not
  bytes — a byte threshold starves the slow client it exists to protect.
- **Staging and trash live INSIDE the target root as dot-directories**, skipped
  before the walker upserts anything, which is what makes commit and delete
  same-filesystem renames. Staging under `dataDir` is a cross-device copy
  wherever the library is a separate mount — the normal case.
- **The durable upload offset is the meta record, never the staged file's
  size**; ordering is bytes → fsync → offset → fsync, and every open truncates
  back to the recorded offset. Locks are refcounted per `(session, file)`; a
  session-wide lock passes every locking test while quietly serialising a folder
  upload.
- **An upload session is aged from its last accepted chunk** (2026-10-09,
  backlog B213). `fileState.UpdatedAt` is stamped on the `.meta` the chunk
  already rewrites; the manifest stays immutable. The idle window is
  `SessionTTL` (default 24h). An absolute cap of seven days, or the
  configured TTL when that is longer, still sweeps a session that keeps
  receiving bytes: uncommitted staged bytes do not outlive the library trash
  window, and a longer idle window the operator set is honoured. A meta
  written before the field existed falls back to that meta file's mtime, then
  to `CreatedAt`. An orphan whose manifest does not parse stays on the
  directory mtime. Trash stays on the stamp directory name. The recorded
  field outranks a touched or back-dated meta mtime, and an idempotent
  resend of a finished file does not move the activity. An empty write to
  a file that is still short does not refresh it either: `io.Copy` of an
  empty reader returns 0 and no error, and that chunk leaves `.meta`
  alone after the digest check and the sync. A zero-length file's first
  empty chunk records the empty digest, which is what completes it.
  (`TestSweepKeepsASessionThatKeepsReceivingChunks`,
  `TestSweepRemovesASessionIdlePastTheTTL`,
  `TestSweepRemovesASessionPastTheAgeCapWhileItIsStillActive`,
  `TestSweepCapFollowsALongerIdleTTL`,
  `TestSweepReadsMetaMtimeWhenNoActivityWasRecorded`,
  `TestSweepTrustsRecordedActivityOverTheMetaMtime`,
  `TestSweepDoesNotRefreshActivityOnAnIdempotentResend`,
  `TestSweepRemovesASessionThatReceivedOnlyEmptyChunks`,
  `TestAZeroLengthFileCompletesOnItsFirstEmptyChunk`.)
- **A resumed upload matches a version of the file** (2026-10-09, backlog
  B176). The console matched a stopped session to a new pick by path and
  size, and sent no whole-file digest, so the check in `WriteChunk`
  (`fd.Digest != ""`) never ran. A file retagged in place, same size,
  kept the staged prefix and took the new bytes for the rest. Each
  chunk's `Content-Digest` matched the bytes in that request, the running
  hash was of the splice, and with nothing declared the commit reported
  `committed`. The bridge then serves that file bit-exact. The session
  records, at create, the client's `File.lastModified` in unix
  milliseconds (`modified`) and a fingerprint, `hex(sha256(head))`
  concatenated with `hex(sha256(tail))` over a 64 KiB window at each end
  (`fingerprint`, 128 hex characters). `sessionKey` is path, size,
  modified and fingerprint, and it returns null when any entry lacks a
  positive modified and a 128-character fingerprint, so a session written
  before those fields, or a pick the browser could not identify, starts
  over. The fingerprint is a 128 KiB read. The owner declined an up-front
  whole-file hash (about 82 MB/s in the page, about 13 s per GB): a new
  session declares no `digest`. A client that does declare one still gets
  the completion check (`digest_mismatch`), and chunk `Content-Digest`
  is unchanged. `modified` (`File.lastModified`) is a separate identity
  field `sessionKey` checks, so an mtime change starts a new session on
  its own. The fingerprint covers the head and the tail: a FLAC tag at
  the head, a DSF or WAV tag at the tail, and an M4A `moov` at either
  end. The residual is a change only in the middle, with the size and
  the mtime preserved: that pick resumes, and with no declared digest the
  splice commits. (`TestASameSizeEditDoesNotResume`,
  `TestUploadSHA256MatchesNode`,
  `TestANewSessionReadsOnlyTheFingerprint`,
  `TestCreateKeepsTheResumeIdentity`,
  `TestASplicedUploadWithADeclaredDigestIsNotCommitted`,
  `TestUploadSessionListsTheResumeIdentity`.)
- **Committed files are 0644** (the staged mode survives the rename), and trash
  age comes from the `<stamp>` DIRECTORY NAME — `os.Rename` preserves mtime, so
  an mtime-driven sweeper purges oldest-content-first the instant it lands.
- **Deleting takes an explicit path list, never a prefix** — that sidesteps the
  case-fold class of a PREFIX (a `LIKE` scope reaching a case-twin folder)
  rather than getting it right. It did not sidestep a path in the list
  spelled otherwise than its row, which a case- or normalization-insensitive
  volume moves all the same: this bullet said "entirely" until backlog B219,
  whose delete of `artist/ALBUM/01.flac` retired no row and rescanned the
  folder a second time. The trash spells each path as its folders list it
  first (the B219 bullet under **Scanner**).
- **A present empty trash-id list purges nothing** (2026-10-09, backlog B180).
  `Purge(nil)` and a bodyless `DELETE /api/library/trash` still empty the
  trash — that is the console's "Empty trash". `{"ids":[]}` is a present
  scope, the same rule as `{"albumIds":[]}`: `Purge` returns
  `ErrInvalidPath` ("no entries given") and the handler answers 400. The
  gate is inside `Purge`, so a handler check in front of it would leave a
  reverted `Purge` green. `{"ids":null}` and `{}` decode to nil and stay
  purge-all. (`TestAnEmptyIDListDoesNotEmptyTheTrash`,
  `TestPurgeOfAnEmptySliceRefuses`, `TestPurgeWithNoIDsEmptiesEverything`,
  `TestPurgeIsWhatActuallyReclaims`.)
- **A library path is never trimmed** (2026-10-09, backlog B178).
  `validRel` and `splitID` refuse a path or id that `strings.TrimSpace`
  would change, and `ValidateRelPath` refuses the same shape, so an upload
  cannot create a file the trash API cannot name. The refusal is for the
  whole trash request, before any move: one padded path answers 400 and
  leaves every file where it was. `validRel` removes one leading `/` and
  then checks, so `"/ Various/Album/01.flac"` is the padded name
  `" Various/..."`. Checking before the strip let it through, Trash moved
  that file, and `List`'s id failed `splitID`, so Restore and `Purge(nil)`
  could not name it. `ValidateRelPath` refuses a leading `/` as absolute
  and does not strip one, so its padding check stays on the raw string.
  A space inside a segment (`Artist/ Album/01.flac`) is that segment's
  own name. Upload can create it (a segment that ends in a space or a dot
  is what Windows strips, and a leading space inside a segment is kept),
  and trash must still be able to name it. (`TestAPaddedPathDoesNotTrashTheUnpaddedFile`,
  `TestALeadingSlashThenASpaceIsRefused`, `TestValidateRelPath`.)
- **A destination that cannot be stated is not "nothing there"**
  (2026-10-09, backlog B179). `commitOne` (when not overwriting) and
  `Restore` proceed only on `fs.ErrNotExist`. Any other stat error fails
  that file, with a reason that names the error and not the absolute path.
  A directory at the path stays "already exists". `Restore` takes the
  commit's destination lock (`LockDestination` / `WithDestinationLock`,
  bound in `runServe` after the upload manager exists) and releases it
  before the next entry — a `defer` inside the loop would hold every
  earlier path until `Restore` returns. (`TestACommitWhoseExistenceCheckHitsEIOLeavesTheFile`,
  `TestARestoreWhoseExistenceCheckHitsEIOLeavesTheFile`,
  `TestARestoreAndACommitToOnePathTakeTheSameDestinationLock`,
  `TestUploadReclaimableIsWiredInProduction`.)
- **A restore puts the file back under the root it was trashed from** (2026-10-09, backlog B177) → History-rules-admin-console.md
- **The console writes nothing under a library root that reads as a volume not
  mounted: an upload's create (its staging and every destination it declares),
  a session found in no root (its commit, its read, a chunk, its abandon), a
  chunk whose session it finds, an upload's commit and a trash restore are
  refused whole, before anything is written, with 409 `root_not_mounted` in
  the hold's words** (2026-11-07, backlog B776, and its review's round 2).
  Where the bare mount point a volume leaves is the service user's to write,
  an upload or a restore while the volume was away left library content there,
  which the scans then read as the root's and reaped the volume's rows under,
  and the volume, mounted again, hid it (the guard's bullet under **Scanner**,
  `scanner.md`). Staging lives inside its root, so a session created there
  landed on the bare mount point and the remount hid it; a session on the
  volume was not found while the volume was away, and each route that looked
  for it answered 404, which the console reads as an upload lost; a commit
  joins a path onto its session's root and a restore onto the root its entry
  was trashed under, so either reached a root nested in that one; and a
  restore runs its entries in turn, so one refused after another had been
  renamed back would have answered an error in place of that success and its
  rescan. The managers ask a guard for every path a request would write before
  they write anything (`upload.WithRootGuard`, `trash.WithRootGuard`; serve
  passes the scanner's, `manifest.Scanner.WriteGuard` on `scanCtx`), which
  looks at the deepest configured root that owns each path, as its elements
  spell it and where the write lands (round 2: a link in a healthy root to
  another root's folder, which the write follows; the guard's bullet under
  **Scanner**): a create's staging and its destinations, a chunk's staging
  (round 2: a session found is no proof its root reads as it did, a root that
  kept its staging folder while its library content went, or an old session's
  staging left on a bare mount point; asked at every chunk, the answer never
  kept), a commit's destinations (`commitTargets`), a restore's
  (`guardRestore`). A session in no root, or a restore entry in no root's
  trash, asks every root's own look, since its id names no root: with more
  than one root, one gone for good is then answered so too while any root's
  volume is away. The answer (`writeRootAwayRefusal`, from `writeUploadError`
  and `writeTrashError`) names the root by its folder's name and no path, and
  is logged at Info with the root. The upload page shows it with Try again,
  outside the review it hid (`showUploadFailure`), which carries on the same
  session (`retryUpload`: read again from the server, the files it holds
  complete passed over by `transferAll`, then committed), never a new session
  or a finished file sent again; a refusal at create leaves the review and its
  Upload button where they were. A chunk's refusal keeps its code (round 2:
  `putUploadChunk` reads a refusal's body once, where it handed
  `errorFromResponse` a 409's body it had read for an offset, so the page
  offered no Try again), and a transfer that fails answers only once every
  worker has settled, its other workers stopped at their next chunk
  (`transferAll`), so Try again never runs beside an old worker; a worker's
  failure no longer sets the operator's Stop (then `uploadState.aborted`, a
  run's own flag since B797, the next bullet), which the retry cleared and an
  old worker's late failure had turned into a stop of the retry. The first
  upload or restore into a fresh, empty root on a healthy
  disk, which the index holds nothing of, is never refused; a configured root
  whose path is not there at all, the index holding none of its rows, takes
  its first upload, which makes its folder (round 2; a public serve starts
  over such a root, a loopback one refuses it at its start), while one the
  index holds rows under, and one unreachable but for its absence (a
  permission, a link to nothing), is refused, nothing made. One case stays
  open: backlog B776, item 7. **Don't write any of a request before its roots
  are looked at, ask the root a request names in place of the deepest that
  owns each path, ask the root a request names in place of where the write
  lands, refuse part of a request after writing another part, answer a session
  or an entry in no root with 404 while a root reads as not mounted, take a
  chunk without asking its staging's root, name a path in the refusal, give
  the retry a new session, hand `errorFromResponse` a response whose body was
  read, answer a transfer's failure before every worker has settled, or let a
  worker's failure set the operator's Stop.**
  `TestAnUploadIntoARootThatReadsAsNotMountedIsRefusedAndWritesNothing`,
  `TestAnUploadSessionOnAVolumeThatIsAwayAnswersTheRefusalNotNotFound`,
  `TestAWriteThroughAHealthyOuterRootIntoAnAbsentNestedOneIsRefused`,
  `TestARestoreIsRefusedWholeBeforeItRenamesAnything`,
  `TestTheFirstUploadAndRestoreIntoAFreshEmptyRootAreNotRefused`,
  `TestAWriteThroughALinkIntoAnAbsentNestedRootIsRefused`,
  `TestAWriteThroughALinkIsAskedOfTheRootItLandsIn`,
  `TestAChunkIntoARootThatReadsAsNotMountedIsRefused`,
  `TestAWriteIntoARootUnreachableButForItsAbsenceIsRefusedWithNoRows`,
  `TestAChunkRefusalKeepsItsCodeAndAFailedTransferSettlesFirst`,
  `TestARefusalTheReviewHidOffersARetryOfTheSameSession`,
  `TestTheConsoleRetriesARefusedCommitWithItsSessionOnceTheVolumeIsBack` and
  `TestTheConsoleSettlesAFailedTransferBeforeItOffersItsRetry` (both under
  node, where node is installed) and cmd/bridge's
  `TestTheConsolesLibraryWritersAreGuardedInProduction`,
  `TestAPublicBridgesFirstUploadIntoARootNotMadeYetMakesIt`,
  `TestAPublicBridgeRefusesAnUploadIntoAGoneRootTheIndexHoldsRowsUnder` and
  `TestALoopbackServeRefusesARootWhosePathIsNotThere` pin it.

- **One upload owns the upload page at a time, from before its first await**
  (2026-11-08, backlog B797). A run, Upload's (a new upload or the resume of
  an interrupted one) or Try again's, takes the page, its files and its
  session in `beginUploadRun`, before its first await, and works on what it
  took (`run.picked`, `run.session`, `run.state`), never on `uploadState`,
  which a later pick replaces: Try again read its session before it read the
  files to send, and a batch picked meanwhile with the same path and size and
  other bytes was what the old session was then sent, a splice no chunk digest
  sees and no whole-file digest is declared to catch. After every await a run
  asks whether it may go on (`uploadCheckpoint`), and right before each
  request whether it may still send: each chunk after its read and hash, a
  digest mismatch's re-send included, and its session's create; a chunk's
  request asks too whether its transfer has failed (`failed`, round 2): a
  worker reading or hashing its chunk when a sibling's chunk failed sends
  nothing more. A commit already asked for may land; its report is said
  only where the run still
  owns the page (`uploadOwns`), and its catch and finally go through
  `showUploadRunEnd` and `endUploadRun`, which ask first. Refused, not
  superseded, since a superseded run would leave its session with no control
  on the page: while a run owns it, both pickers, Upload, Try again and
  Discard it are disabled (`setUploadBusy`, the pickers' labels dimmed),
  `stageFiles` refuses, the drop target's handler refuses a drop (a div no
  disabled state stops), and the note in the drop zone (`upload-busy`) says
  why. A dropped folder is staged only where the page holds the same upload,
  with the same count of runs (`runs`, counted in `beginUploadRun`), as when
  its reading began (round 2): a run begun since, under way or ended (its
  report, or the Try again it offers, the page's now, since an ended run
  leaves its upload in place), a pick, Cancel, a commit's report and a
  navigation each refuse it. Stop is offered from Try again's start, and a
  stop puts its session on the page's list of interrupted uploads at once,
  at the list's end so the banner's session, the one Discard it takes, stays
  the first, then reads the list back (`showUploadStopped`): choosing the
  same files carries the session on, as the stop's words say, even before
  that read answers (round 2: the controls came back first, and a pick in
  between started over in a second session). That list is the console's,
  kept across a navigation, and has a generation (`resumableReads`, round
  3): the page changes the list itself where the server's answer has
  changed before a read could say so, Stop putting its session on it (in
  place of the copy the list holds already, if any) and taking off, once
  answered, a commit's session whatever its files' outcomes and whether or
  not the run still owns the page, Discard it's, and the one the pre-flight
  deleted; each change advances the generation and draws the banner again
  from the list's first session (`changeResumable`, `forgetResumable`,
  `renderResumable`). A read asked under an older generation, or older
  than one the list took, or one that fails, changes nothing; a read asked
  under the current generation is the server's word and replaces the list,
  a session deleted elsewhere going with it; a page draws the list as it
  stands before its first read (`wireUpload`, round 4: a boosted navigation
  keeps the list while the new page's banner starts hidden, so a failed
  first read left the list holding a session the banner never showed, and
  Discard it out of reach); a session Discard it is deleting is passed over
  by both resume matches until its delete answers (`resumableDiscarding`,
  round 5: the same files chosen meanwhile resumed the session being
  deleted), and a refused delete gives it back; while it is pending a second
  Discard it asks nothing, the banner says the upload is being discarded,
  and Try again refuses that session and goes once it is deleted (round 6);
  and a stale read that finds no
  read asked since the change asks one (a commit landing after its page was
  left changes the list and asks none). A session's offsets follow its
  chunks' answers (`transferAll`), so a stopped session's banner says what
  the server holds. Before round 3 the page-load read, answered before
  Stop's session existed and delivered after Stop, took the session off
  the list, a failed read emptied it, and the same files chosen again
  started over in a second session; and a read answered before a commit
  listed the committed session again. Cancel while a run prepares
  stops it and clears the page at once, a session the server made meanwhile
  left an interrupted upload; a
  navigation (wireUpload's abort) stops the run and clears the page's upload,
  and the library root's read, a read of the list and what Discard it says
  touch only the page they were asked on, while a change of the list draws
  the banner of the page shown. **Don't read `uploadState` in a
  run's chain, take a run's files or session after its first await, touch the
  page or the state after an await without the run's ask, make a request
  without `uploadCheckpoint` right before it, send a chunk without asking
  its transfer's `failed` right before it, leave a picker, Upload, Try
  again, Discard it or the drop target live while a run owns the page,
  stage a dropped folder whose reading saw a run begin or the page's upload
  change, give a stop's controls back before its session is on the page's
  list, let a read of the list asked before the page's own change of it,
  or one that fails, change it, merge a read into the list by session id
  (a read held across a commit lists the committed session again), leave
  a session the server no longer holds on the list until a read, draw the
  banner from anything but the list's first session, supersede a running
  upload with a pick, or let a run that lost the page speak or give back
  controls.** `TestAnUploadRunOwnsThePageFromItsFirstAwait`,
  `TestAnUploadRunSendsNothingOnceItMayNotGoOn`,
  `TestTheUploadPageRefusesAnotherUploadWhileARunOwnsIt` and
  `TestTheListOfInterruptedUploadsTakesNoReadOlderThanThePagesOwnChange`
  pin the shape;
  `TestARetrySendsOnlyTheFilesItBeganWith`,
  `TestASiblingSendsNothingOnceAnotherWorkersChunkFailed`,
  `TestStopAndCancelEndARunWhereverItIs`,
  `TestNoContinuationTouchesAPageItNoLongerOwns`,
  `TestTheResumePathIsRefusedWhileARetryRuns`,
  `TestAnOrdinaryUploadRetryResumeAndStopAreUnchanged` and
  `TestALateOrFailedReadOfTheListKeepsWhatThePageChanged` run the page under
  node, where node is installed, through its wired events, against the
  console's real handlers.

- **A CSS grid with no `grid-template-columns` sizes its track to the WIDEST
  item's max-content, and no Go guard can see the result.** `.deleted-list`
  copied `.unresolved-list`'s `display: grid; gap: 2px` and one long playlist
  name resolved the implicit `auto` column to **925 px inside a 317 px panel**
  at 375 px: rows overflowed, every action button left the viewport, and the
  list grew a horizontal scrollbar. `min-width: 0` on the child does NOT fix
  it — the TRACK is what grew; `minmax(0, 1fr)` on the list plus `min-width: 0`
  on the grid ITEM is what lets an ellipsis apply.
  `TestPlayerEmittedClassesAreStyled` was green throughout, because the class
  HAD a rule: the markup was correct and the page rendered wrong, which is the
  exact failure that test describes and cannot detect. **Drive the real console
  at 375 px with a deliberately long fixture string**, and check
  `scrollWidth == clientWidth` rather than eyeballing it. (2026-09-20)

- **A control the server will refuse must not look live, and the panel reads the refusal's own predicate** (2026-09-28) **Don't serve the configured `optimizeEnabled` instead** **The panel-wide note must close wherever the upscale gate does** → History-rules-admin-console.md
- **A tray redraws the page only through its spec's `onSaved`, and a page
  redraws only for a switch it draws from** (2026-09-28, CodeRabbit on
  #1068). A feature tray saves one switch and repaints nothing else, so
  after the CarPlay kind's tray said "Saved." the row beside it still said
  "switched off" over a disabled button until the next render.
  `saveTrayField` calls `onSaved(field)` once for a save the server
  answered `live` (with a reason or without), after the snapshot, the
  status line and every other tray have the new value, and outside the
  `try`, so a callback that throws cannot turn a save that landed into
  "Save failed". Never for `restart` or `unchanged`: nothing on the page
  moved, and a redraw that took the tray would take the restart
  instruction in it with it. The variant panel's trays call its own
  redraw (the bullet on the panel's in-place redraw, below): the CarPlay
  kind's tray for its one switch, and the panel-wide tray for
  `upscaleEnabled`, and for `optimizeEnabled` once generation is on:
  while it is off nothing the panel draws depends on the CarPlay switch,
  so a redraw for it would fetch and repaint the same panel for nothing,
  the reason Generate does not redraw either. **Don't make a tray redraw
  by itself, or a page redraw for every field.**
  `TestATrayCallsOnSavedOnlyAfterASaveTheServerAppliedLive` runs the
  shipped `buildFeatureTray` and save under node, and
  `TestAVariantTraySaveRedrawsThePanelWhereTheSwitchChangesIt` the shipped
  panel on the summaries the album detail serves.
- **…and a page that redraws after a save reads what it draws from the server, never the page seed** (2026-09-28, backlog B35) **nothing a gear on a player page can save belongs in it** **The player also drops the trays' shared settings snapshot on every route** **A drop also discards the answer to a request made before it** → History-rules-admin-console.md
- **…and a tray save gives focus back to its switch** (2026-09-28). A save
  disables its switch while the PATCH is out, and a browser moves focus off
  a focused control that becomes disabled (the focus fixup rule) and does
  not give it back when the control is enabled again (measured on Chrome
  152). So every tray save left a keyboard user's focus on the body,
  whatever the answer and whether or not the page redrew: on the Smart
  mixes page the focus was gone before the in-place redraw ran, and
  equally for the Audio analysis switch beside it, whose save redraws
  nothing. `saveTrayField` notes whether the switch had focus before it
  disables it and gives focus back once the save is over, unless something
  else took focus meanwhile, and never takes focus the switch did not have.
  `TestATraySaveGivesFocusBackToItsSwitch` runs the shipped save under node
  with the fixup rule modelled in the harness. **Every other control the
  console disables while a request is out lost focus the same way** (the
  Jobs page's `wireJobButton` buttons among them, measured on "Scan now"),
  until 2026-09-29: the next bullet is the rule for all of them.
- **Every control that disables itself around a request goes through `setDisabled`, which gives focus back** (2026-09-29, backlog B68) **The player reaches it through `window.BridgeControls`** **Never write `.disabled = true` or `= false`, or the attribute forms, outside the helper** **Since B1093 its hold on a control disabled under the focus, and the giving back, are the focus owner's (`focusOwner`, the bullet after Now Playing's): an enable that finds the control still focused ends the hold, and a request that ends with no enable, or takes its control out, is settled by its caller (`initConsoleSessions`, `applyPairing`).** → History-rules-admin-console.md
- **A tray offers no switch the control plane owns** (2026-09-28, backlog
  B35). Trays ignored `deployment.managedSettings`, so on a managed bridge
  they offered switches the settings PATCH refuses whole: the album page's
  Variants gear offered PCM upscaling and CarPlay, and a click answered
  "Save failed: these settings are managed by the control plane…", and
  the Jobs page's Backups and Update checks gears offered nothing else
  (seen in a browser). `applyTrayManaged` HIDES a managed row and disables
  its input, as `hideManagedSettings` hides the field and the library page
  leaves out the roots form, and hides the gear once no field row and no
  note row is left (a note is written for the reader whatever the
  switches). **Hidden, not greyed**: a greyed switch on a hosted bridge
  reads as something to earn. A change dispatched to a managed row anyway
  sends nothing (`saveTrayField`'s guard). The managed set is the
  snapshot's EFFECTIVE `managedSettings` and outlives a snapshot drop, so a
  tray built after the first snapshot leaves the row out from its first
  paint; on a fresh page load it is unknown until the tray's settings
  fetch lands (2 ms on loopback), and every row shows disabled meanwhile,
  the Settings page's own window. `TestATrayOffersNoSwitchTheControlPlaneOwns`
  runs the shipped tray under node. **Two controls outside the trays
  offered a managed field** until 2026-09-29 (the Jobs page's fingerprint
  Enable button, the Duplicates page's policy radios): the next bullet.
- **A control on the page that offers a managed field is hidden like a tray's row, and one that only offers a change waits to know** (2026-09-29, backlog B68) → History-rules-admin-console.md
- **The variant panel redraws IN PLACE after a tray save** (2026-09-29, backlog B68) **Don't let `reconcile` move a node the panel owns that is already in place: detaching a node takes the focus out of its subtree.** → History-rules-admin-console.md
- **A job card says why a switched-on job is inactive in a note of its
  own, never over its description, and never asks for a restart a live
  gate does not need** (2026-09-28, backlog B45). The analysis and
  fingerprint cards wrote "Enabled but inactive: … Restart after fixing."
  over their description, false since #781 made both gates live, and
  nothing wrote the description back: in a browser, with sox taken off the
  running bridge's PATH and put back, the analysis card read "active" with
  "Analyze now" beside that sentence until a reload. `showJobDegraded` is
  the one note for the three cards whose gate probes a tool (analysis,
  fingerprinting, CarPlay pre-generation), hidden again once the card reads
  active. The fingerprint surfaces said "restart" three more times (the
  Enable button latched "Enabled — restart to apply" for good, its hint,
  the tray's "degrades to off at startup"), and the Settings chip beside
  the switch read `enabled` as running, so it said "active" beside a card
  that said degraded: #1067's upscale-chip defect, one switch over. **A
  chip or badge reporting a gate reads the gate (`active`), never the
  switch.** `TestAJobCardSaysWhyItIsInactiveBesideItsDescriptionAndClearsWhenActive`
  and `TestTheFingerprintChipReadsTheGateNotTheSwitch` run the shipped
  `renderJobCards` and `renderSettingsPrereqs` under node.
- **…and a card's LIVE counters follow the gate its badge reads, never the pool's existence** (2026-09-29, backlog B113) → History-rules-admin-console.md
- **…and a card says when its next sweep is due only while its gate is
  open** (2026-09-29, backlog B156). Every sweeper loop runs on every
  bridge whatever its gate says (#781), and `runSweepLoop` arms the next
  pass from the interval alone, so with the features at their defaults the
  analysis, fingerprint and CarPlay cards read "off" beside "Next sweep:
  in 5h", and the smart mixes card, switched off, "Next run: in 23h" (seen
  in a browser on a real serve), each for a pass its gate refuses:
  `runSweepLoop`'s own dormant branch clears the time for that reason.
  `nextSweepWhileOpen` (handlers_jobs.go) leaves a gated card's
  `nextDueAt` out while the card's own gate is closed, read once for the
  snapshot (the analysis, fingerprint and CarPlay `active`, the smart
  mixes' switch), in `/api/jobs` and in the SSE `analysis` frame, which
  paints the same analysis line; the console renders the absence as "—".
  **The gate, never the switch**: a card switched on over a missing tool
  is closed too, since its next pass runs only if the tool is back by
  then, and it turns active, time and all, within a minute of that. The
  recorder keeps the time; only the payload leaves it out. **A card added
  with a next-run field is classified, or the build fails**:
  `TestEveryNextRunOnTheJobsCardsIsClassified` walks the snapshot type for
  every `next*` field and requires `nextSweepPaths` to say whether a closed
  gate withholds it (the scanner's, the backups' and the duplicates' are
  ungated, each with its reason).
  `TestAJobsCardSendsItsNextSweepOnlyWhileItsGateIsOpen` moves each switch
  apart from its gate, and `TestTheJobsCardsSayNoNextSweepWhileTheirGateIsClosed`
  runs the shipped renderJobCards and applyAnalysisStats under node over
  the payloads served.
- **A gate on a query parameter reads the PARSED predicate, never the
  parameter's presence.** The player sends `needs=all` on every default
  grid load (its default is the literal `all`, and `qs()` drops only the
  empty string), and `parseVariantFilter` maps `all` to no filter — so
  #913's variant-free coverage skip, gated on `q.Get("needs") != ""`,
  never ran for the live grid on exactly the libraries it was built for,
  and its test passed because it sent no query at all. Parse first, gate on
  `pred != nil`, and **test with the query the client actually sends**. An
  active filter with no snapshot is REFUSED (503 `coverage_unavailable`),
  never dropped: `filterAlbums` served the unfiltered library under a
  plausible total beneath a comment calling that the safe direction. (#915)
- **An `<a class="btn">` inside running text needs `display: inline-block`.**
  An inline box's vertical padding does not grow its line box, so the
  pill's padding spills over the line above — the post-upload "Browse your
  library" link overlapped its sentence by 4.4 px with the UA underline
  showing through. Every other `.btn` is a `<button>` or sits in a flex
  row, which is why only this one did it. Measured in a browser. (#920)
- **Below 1024px, a rail child that is not inside `.sidebar-drawer` is in
  the TOP BAR.** `header.sidebar` is a flex ROW there, and the space meter
  was added as a plain rail child: on a public bridge with uploads enabled
  the bar at 375px held "42 GB free", the live dot, the theme pill and
  Sign out beside the 44px hamburger, so the head shrank to 57px, the mark
  sat under the button and the library name rendered at 0px of its 70.
  The meter's gate is `upload.enabled || upload.minFreeBytes > 0`, NOT the
  deployment mode — which is why the demo tenant, same binary, looked
  fine. The nav, the meter and the foot block now share one wrapper that
  the breakpoint hides and reveals; it is `display: contents` on the
  desktop rail, so that column is unchanged (measured identical against a
  main build), and `TestEverythingBelowTheBrandIsInTheDrawer` pins the
  header to exactly two element children — put a new rail element inside
  the wrapper unless it has a case for the bar. The live dot stays in the
  bar as a SECOND `.conn-badge` inside the brand — dot-only there, hidden
  on the desktop rail — because the foot's `#conn-status` is inside the
  hidden drawer and its `aria-live` region would announce nothing on a
  phone; `applyConnState` updates every `.conn-badge`, so each viewport
  shows exactly one live region. (The first form was a `:has()`-coloured
  pseudo-element; CodeRabbit caught the silent live region.) Verified in a
  browser at 375 / 430 / 1280, dark and light, with and without the
  meter; the Go suite sees only the containment. (#934)

- **A playlist's M3U8 export can write library paths (backlog B339, question 5; the owner's decision of 2026-10-18).** `GET /api/playlists/export?…&format=m3u8` writes each local item's absolute path on this host, as before; `&paths=relative` writes its manifest path instead, which the iOS app's own M3U8 export writes for a bridge source: relative to the library's root, the root's folder name first in a multi-root library, so there the file resolves only beside the root folders (the button's tooltip says so). A path that starts with `#` or whitespace is written `./`-prefixed (`m3uRelativeLocation`, the app's `locationLine` rule), an item that no longer resolves stays an `# unresolved:` comment in both modes, and any other `paths` value is a 400. The playlist page's export row has a fourth button for it. **Don't change the default (a player on this host opens the absolute form), don't write an unresolvable item as a location, and don't let a relative line start with `#` or whitespace.** Locked by `TestM3U8ExportRelativePaths`, `TestM3U8ExportRelativePathsEscapeWhatAnImporterWouldMisread` and `TestM3URelativeLocation`.
- **The Player page's three writes hold the console's lock (`Server.mu`) from their read of the player configuration (`before`) to their answer, and it is not redundant with the holder's** (B601 round 3; Gemini on #1371 read it as redundant; the OpenHome switch since B612). Each write compares `before` with the clone its `CfgHolder.UpdateChecked` changes (`playerInterruption`: `Withholds(before, next)`) and with its answer's `after` (`writePlayerChange`), and the holder's lock begins only at the update. The three writes are the only writers of `output.player` in the process and each takes it (`lockPlayerWrite`), so `before` is the player configuration the update changes; writers that take no console lock (the variants folder's, the UPnP servers') may still change other fields before the clone. Without it, a DAC choice saved between another write's Load and its clone lifts a withholding `before` still shows, and the play that starts on it is stopped unasked and answered as not interrupted. The OpenHome switch compares nothing for an interruption, and takes the lock for its unchanged answer, which reads `before`: without the lock, a value another write saves beside it can be answered unchanged with nothing saved. **Don't take the lock out of any of the three, or load `before` or the answer's `after` outside it.** `TestTheOpenHomeSwitchWaitsItsTurnBehindAnotherPlayerWrite` holds a DAC choice or the player switch inside its turn and requires the OpenHome switch to wait for the console's lock before it reads `before` (red at once with its lock taken out); `TestAWriteBehindADACChoiceAsksBeforeStoppingThePlayItLetStart` parks a choice of the boot DAC inside its turn and lets it go only once the second write (the switch turning the player off, or a third DAC) waits for the console's lock (`testPlayerWriteWaits`, a per-Server hook told when a write finds the lock held, a wait no fake can see) or, with a lock taken out, has read `before`; each lock taken out alone turns it red.
- **The dashboard's player checklist panel shows `GET /api/output/checklist` and is hidden unless the bridge is a player; its Phone line opens the Devices page's own pairing dialog** (B473 B2c). The dialog is one template, `layout.html`'s `pair-dialog`, filled by `pairDialogData` and rendered by `devices.html` and `dashboard.html`, with one opener in app.js (`initPairModal`), which is the one place the console mints a pairing token. The panel loads with the page and on Check again, never on a poll or the SSE tick, and paints with `textContent`. The checklist's lines and words are `internal/outputcheck`'s (output.md). **Don't copy the dialog or its submit into a second place, and don't poll the checklist.** `TestTheDashboardCarriesThePlayerChecklistAndThePairingQR`, `TestThePlayerChecklistScriptIsWired`, `TestOutputChecklistIsInactiveOffAPlayer` and `TestOutputChecklistPassesTheLinesThrough` pin it; the script is pinned structurally, so a node-run test of `renderPlayerChecklist` is still open.
- **A console save of bridge.yaml that is refused or fails answers 500 `save-config` with what to do in words, never the error's text, and logs the error** (2026-10-30, B604, the 0.2.2 logging audit) **Don't write a config save's error text into a console body; add a class to `saveConfigRefusal` with its remedy instead; and don't log the left-unloadable refusal's error again on the console's line, or drop another refusal's.** → History-rules-admin-console.md
- **…and so does every other console error body that carried a filesystem error: what failed and what to do, in words that name no path, with the error logged whole at Error** (2026-10-31, B604's second round: Codex on the integrated branch, and a sweep of the console's 500s beside its findings). `GET` and `POST /api/backups` (`backupsListRefusal`, `snapshotRefusal`: a permission; a file held busy past the read's retries, asked first, since on Windows its last error is an access denial; a stop; or the log, which keeps a player-identity refusal's advice), `GET /api/cert` (the 404 keeps `bridge cert rotate` and the pairing warning without the path; the 500 is a permission or the log), `POST` and `DELETE /api/roots` (`rootStatRefusal`: no folder there, a permission on the way to it, or the stat's own answer through `fsutil.ErrorWithoutPath`; a file; a relative path the working directory cannot resolve; the two basename refusals name the folders by their names, which the app keys tracks by), the four token writes (`writeTokenStoreFault`: what did not happen, a token not revoked or rotated still working, then a permission or the log) and the compaction's 500. Every one wrote the error's text or the path, and a relative root named the bridge's working directory. A path the console shows in a SUCCESS body stays (the roots); the backups' bodies have named none since B653 (the next bullet), whose create logs the prune's warning (`TestPruneWarningTextSurfacesBothErrors` pins its text). Status and error codes are unchanged. **Don't write a filesystem error's text, or a path a request carried or resolved, into a console error body; add a class with its remedy.** `TestABackupThatFailsAnswersWithoutAPath`, `TestTheCertificateTileAnswersWithoutAPath`, `TestARootTheConsoleRefusesIsRefusedInWords`, `TestATokenWriteThatFailsAnswersWithoutAPath`, `TestACompactionThatFailsAnswersWithoutAPath` and `TestTheConsoleSaysWhatFailedByItsClass` pin it.
- **…and the console's install and rollback answer backlog B898's three classes in fixed words that name no path, before every other class: 500 `recovery-required` for a binary not on disk (a put-back that left none, or the recovery latch's refusal), 500 `marker-not-restored`, and 409 `binary-in-use` for a hold that ended it with the binary in place, each error logged whole at Error (`mapUpdaterError`, `updaterWords`, `logUpdaterFailure`; `classifyUpdateError`)** (2026-11-15, backlog B898). **Don't put an updater error's text or a path in these answers, or answer a class out of that precedence.** `TestTheConsoleAnswersEachUpdaterOutcomeInWords` and `TestClassifyUpdateError` pin it; what stays open beside it is backlog B898's F2.
- **The console's backups read the snapshots' manifests and name no path, and the verification of a snapshot it takes is a job of the server's** (2026-11-09, backlog B653 PR 1; the rules of the verification itself are `cli-serve.md`'s) **Don't verify on the request's context, answer the create before the capture is written, put a path back in a backups body, log a published or unfinished write as not recorded, or let a backups surface run a verification or read the live database.** → History-rules-admin-console.md
- **The console's server takes its `ErrorLog` from handshakelog on plain HTTP too** (2026-10-31, B604's second round). It was nil there, net/http's default, on the reasoning that plain HTTP has no handshake to fail, and net/http's recovered-panic line names the client it was serving; `ServeListener` starts from `handshakelog.ErrorLog()` and its TLS branch takes Wrap's pair, as before. **Don't leave it nil.** `TestEveryServeHTTPServerRedactsPeerAddresses` (cmd/bridge) finds every `http.Server` in the module.
- **The redacted log export and the bug-report bundle keep a `dac` attribute's USB IDs alone: `redactLogLine`'s first rule (`dacTextRe`, `dacJSONRe`) takes a quoted `dac` value as slog's text handler writes it (`dac="vvvv:pppp …"`) and as its JSON handler does (`"dac":"vvvv:pppp …"`), with any spacing around the key and the `=` or the `:`, reads it whole to its own closing quote, escapes included, and keeps `vvvv:pppp`; an unquoted `dac=vvvv:pppp`, and a quoted value that does not begin with the IDs, stay as they are; the bundle's header and the Diagnostics page's text for the redacted export say so** (2026-11-14, B882L; the player's labels are `player.md`'s). Both handlers escape a quote and a backslash in a value, and a product string may hold either (`dacprofile`'s `checkProduct`), so a rule that stopped at the next quote would leave the rest of the product string behind; and the rule runs before `quotedPathRe`, which reads a quoted path to the next quote whatever escapes it, so inside a product string that holds one it would end the value's escaping early. The export without redaction, and the bundle with `redact=false`, give the lines as written. **Don't run another rule before it, read the value to the next quote, take a backslash for anything but an escape, or redact the export the operator asked for unredacted.** `TestTheRedactedExportDropsADACsProductString`, `TestTheBundleDropsADACsProductString`, `TestTheUnredactedExportKeepsADACsProductString`, `TestTheDACRuleReadsTheWholeQuotedValue`, `TestADACLineFixtureIsWhatTheHandlersWrite` and `TestTheBundleAndTheConsoleSayWhatTheRedactionDrops` pin it.
- **The Player page (`/output`, B601) shows and changes the bridge's own player from the serving process alone, and every route of it refuses on the server where the player cannot run** (2026-10-31). Its status, `GET /api/output/player`, is cmd/bridge's (`Deps.PlayerOutput`, `serve_player_console.go`) over serve's boot plan, its `bridgePlayer`, GET /v1/outputs' own view (`bridgeOutput.Facts`), the engine's snapshot and the live config: never MPD's (`bridge output player`), and this package imports no player package. The switch (`POST /api/output/player/enabled`), the OpenHome switch (`POST /api/output/player/openhome`, B612, below) and the DAC choice (`POST /api/output/player/dac`) write `output.player.enabled`, `.openhome` and `.device` through `CfgHolder.UpdateChecked` (all three in `configWriters`), answer `restart` or `unchanged` (nothing written), and say `interrupted` when the change withheld what the running player played (player.md), whether it sounded read in the write's config turn just before its save (`PlayerOutput.Sounding`), since serve's player withholds the output as soon as the save is stored. A write whose change would withhold the output of a player that sounds, both read in that turn, is refused with 409 `would_interrupt`, nothing saved, in words that say what it stops, unless it carries the operator's go-ahead (`interrupt: true`); the page asks in those words (`playerOutputPost`) and sends it again, and never decides from its last status, which can predate a play an OpenHome controller started since (the PR's review). Each route refuses before anything is read or written, and the writes again on the clone in the turn: a public bridge, a signed-in session included (403 `player_not_available`); `managedSettings` naming `playerEnabled`, `playerOpenHome` (which a managed `playerEnabled` owns too: config's `managedSettingImplies`) or `playerDevice` (403 `managed-setting`); a host that is not Linux (409 `player_not_supported`); a player block that does not read (409 `player_block_unreadable`: a save would write its old text back). The settings PATCH takes no player key, and a write needs one JSON object with nothing after it but white space (`csrfGuard` passes a bodyless POST; `decodePlayerBody` decodes what follows as a second value, which must be the body's end, since `Decoder.More` let `{...}}` through until B612). A body its reader could not read whole (a client that stopped sending, or reset the connection: a `*net.OpError` naming both ends of the socket) is answered 400 `bad_json` in fixed words (`playerBodyUnread`) and logged at Info with the write's route constant (`playerRoute*`, which `decodePlayerBody` takes from its caller) and one class of the reader's failure decided by its type through its chain (`bodyReadClass`: `timeout`, `reset`, `closed`, `eof` or `other`), never the error's words, which can name both ends of the socket and which a scrub of addresses missed in three rounds (B601's round 4); a fault of the JSON inside the object, or of its size inside it or after it, keeps the decoder's words, trailing JSON or content after the object answers "one JSON object, and nothing after it", and a reader's failure, inside the object or after it, `playerBodyUnread` (B601's rounds 2 and 3). A DAC is chosen by a selection token a listing hands out, kept server-side with the unit's identity and enumeration and the binding each kind builds; the choice reads the box again in the write's config turn, just before the save (checked before the locks, it went stale while the write waited for them: the PR's review), and refuses (`stale_selection`) unless it finds that unit, at that enumeration, building that binding; no serial leaves the server but as its label. The page reads its status on load, every five seconds while it is in view and after each write, and lists the box's cards only when asked. The restart is the console's own, `requestBridgeRestart`, the one flow Settings uses. The page offers no DSD control and no command to copy. **The OpenHome switch (B612) sets `output.player.openhome`, the player's OpenHome opt-in (openhome.md), and takes no go-ahead, since it stops nothing**: serve reads the opt-in from its boot snapshot alone, and the running player's admission (the watcher's settings, serve's player's withholding, this view) judges the OpenHome port clash on that snapshot too (`config.PlayerEnabledAsBooted`, B612's second round), so no live opt-in reaches what runs; the switch asks the port of the clone before it saves the opt-in on, whatever `enabled` says (`config.OpenHomePortClash`: a port another listener binds is 409 `player_refused` naming the setting, nothing written), so an opt-in turned on with the player off is saved, and while the opt-in is on the settings save refuses a listener address on the port (409 `openhome-port-clash`, nothing written; openhome.md). Its status is `managed.openHome`, `configured.openHome`, `.openHomePort` (the effective port, 0 a port the kernel picks for each address) and `.openHomeName` (`openhome.FriendlyName` of the live room), a pending `openHome` entry while the opt-in written differs from the boot snapshot's (boot against config alone), and `running.openHomeDetail`, why a Source the player started with is not on the LAN, which the surface follows itself (an address that comes up, a failed bind tried again), so the page offers no restart for it; the running `openHome` stays GET /v1/outputs' view. The page puts it below the player's switch in that switch's panel, hidden with the panel where `playerEnabled` is managed and alone where `playerOpenHome` alone is, labelled "Let the 1-bit app cast to this player", described by the status's name and port, with what it costs 1-bit 2.1 and earlier (they stop listing the box's own MPD player while it is on; 1-bit 2.2 lists both), and a note for the opt-in on with the player off ("Saved. The 1-bit app can cast to «name» once the player is on.", with the player switch's restart line when it waits for one) or one that waits for a restart, in the server's words; a steady state has none, and the status line names a Source that is not on the LAN. **Don't give the page a second status source, write `output.player` around the holder or through the settings PATCH, ask whether the player sounded after the save, check a DAC choice against the box outside the write's turn, stop playback without the operator's go-ahead or ask for it from the page's last status, take a card number from the browser for a DAC, let a refused route read the box or the file, word a restart a second way, add a DSD control to the page, give the OpenHome switch a go-ahead it has no case for, save its opt-in on over a port clash, answer a body its reader could not read in the reader's words, or log anything of the request or the error's words but its route constant and its class, or offer a restart for a Source that is not on the LAN.** `TestThePlayerRoutesRefuseWhereThePlayerCannotRun`, `TestThePlayerWritesAreGuardedAgainstAnotherOrigin`, `TestThePlayerSwitchWritesTheConfigThroughTheHolder`, `TestTheDACChoiceWritesTheBindingItNames`, `TestADACChoiceIsCheckedAgainWhenItsTurnComes`, `TestAWriteThatWouldStopPlaybackAsksFirst`, `TestAWriteThatStopsNothingIsNotAsked`, `TestThePlayerPageAsksOnlyInTheServersWords`, `TestThePlayerPageAsksBeforeAWriteThatStopsPlayback`, `TestAPlayerWriteOverAnEditedConfigIsRefused`, `TestTheSettingsSaveIsNoRouteToThePlayer`, `TestAChoiceOfACardThatChangedSinceTheListIsStale`, `TestEveryPlayerStatusFieldIsRenderedSomewhere`, `TestThePlayerPageOffersTheRestartAsSettingsDoes`, `TestARestartFromThePageWhilePlayingComesBackStopped`, `TestThePlayerPageOffersNoDSDControl`, `TestTheConsoleTurnsTheRunningPlayerOffAndOnAgain`, `TestTheConsoleChoosesAnotherDACAndBack`, `TestTheOpenHomeSwitchWritesTheConfigThroughTheHolder`, `TestTheOpenHomeSwitchTurnsOnWithThePlayerOff`, `TestTheOpenHomeSwitchRefusesAPortAnotherListenerBinds`, `TestTheOpenHomeSwitchTakesOneBooleanAndNothingElse`, `TestAPlayerWriteTakesNothingAfterItsObject`, `TestAPlayerWriteWhoseBodyCannotBeReadNamesNoAddress`, `TestABodyReadFailureIsClassedByItsType`, `TestAPlayerWritesJSONFaultKeepsItsWords`, `TestTheManagedPlayerSettingsHideAndRefuseTheOpenHomeSwitch`, `TestThePlayerPageOffersTheOpenHomeSwitchBelowThePlayersOwn`, `TestTheConsolesOpenHomeSwitchLeavesWhatPlaysAsItIs`, `TestTheConsolesOpenHomeSwitchRefusesAClashAndChangesNothing`, `TestTheNextStartReadsTheOpenHomeSwitchTheConsoleSaved` and `TestTheConsoleSaysWhatTheOpenHomeSwitchWaitsFor` pin it; the page's script is pinned structurally and by the field guard, and its OpenHome switch runs under node where node is installed (`TestThePlayerPageDrawsTheOpenHomeSwitchStateByState`, which skips without it).
- **The Player page names the cause of the player's last play that failed: `running.lastError` is `device_busy` or `permission_denied` (this process may not open the DAC's node), which cmd/bridge's view words (`consoleLastError`) from the attempt of the engine snapshot GET /v1/outputs' facts were read from (`bridgeOutput.facts`); `permission_denied` is the console's word alone, never GET /v1/outputs'** (2026-11-03, B676; Argon's recommendation on the brief). **Don't put it in `/v1/outputs`' lastError or PROTOCOL.md's closed list, derive it from `LastStop` or an error's text, or word it without pointing at the doctor's line, which names the user, the group and the commands.** `TestThePermissionCauseIsTheConsolesWordAlone`, `TestThePlayersPermissionCauseReachesTheConsoleAndTheLog`, `TestThePlayerPageNamesTheCauseOfAPermissionRefusal` and, under node, `TestThePlayerPageSaysWhyItsLastPlayFailed` pin it.
- **The Player page's test tone (B601) is one route, `POST /api/output/player/tone`, answered once the tone has ended, and the page's Stop is that request's end: no route stops a tone** (2026-11-15). In this order: the body, one JSON object (`decodePlayerBody`); `level`, dBFS from -90 to -30, and `seconds`, a whole number from 1 to 30, both required (pointers, so a field left out is told from 0) and checked by `internal/tonebounds`, the backend's own bounds and no player package (400 `bad_json`); `playerRefusal` (unwired, public, not Linux, a block that does not read) on the config loaded once, which `PlayerOutput.Tone` judges the withholding on too; then `Tone` on the request's context. A tone refused before it took the device slot answers 409 with its word as the code; one that took it, 200 with its result alone, never the player's status. It writes nothing and takes neither the console's lock nor bridge.yaml's. Play posts through `API.post` with a signal of the tone's own, which Stop aborts, and so do a navigation inside the console as it begins (B601's round 2: `boostSwap` dispatches `pageLeaving`'s `leave` before its fetch, and the page ends its tone there as Stop does, its scope still ending at the swap), the page's scope and `pagehide`; Stop then reads the status at once and every 250 ms while the tone reads `playing` or `stopping`, each read bounded by what is left of three seconds and by the scope (`API.get`'s signal), and says past them that the stop is not confirmed, by the last tone a read answered (a read that failed or was cut off keeps it; one that answered replaces it, none where no tone runs), leaving the line for the next status to say again (`busyShown`); so do a confirmation that reads a tone neither idle, playing nor stopping (`stop_unconfirmed`) and a tone's own answer `stop_unconfirmed`, so the warning gives way once the DAC closes, and Play takes the flag back, so a newer message wins (B601's round 4), and a Play the bridge refuses (409) keeps its words while the status still reads the tone before it, neither repainted nor left for the next status, until a status reads that tone idle, a later one `playing` or `release_unconfirmed` (`refusalShown`, which every reset of the page's tone takes back; B601's round 5). No status read paints over what the page says of a tone: Play ends every read still out as it starts the tone and as it says the tone's result (`playerOutputSeq`), and a confirmation's read paints only while the confirmation stands (B601's round 3). Hidden, the page ends its tone and a Stop's confirmation; shown again by the back/forward cache (`pageshow`, persisted), on its DOM and listeners, it empties the tone's line, sets Play and Stop as for no tone out and reads the status at once, whose tone the line then says, idle included (`busyShown`). `running.tone` (none for a player that does not run, `idle` while no tone plays) carries its own `lastError`, cleared when the next tone takes the slot; `running.lastError` stays the engine's last play attempt alone. Every word the view and the backend answer has its sentence in the page. **Don't add a stop route or a `StopTone`, answer the tone's request with the player's status, load the config twice in it, write a tone's cause into `running.lastError`, import a player package for its bounds, say a stop was confirmed that the status has not shown, end the tone only at the swap or tear the page's scope down as a navigation begins, read the status past a confirmation's three seconds, or say anything of a tone on a page the cache showed again before its status is read, let a status read from before a tone's start or result paint over it, paint a confirmation's read once it no longer stands, let a read that failed erase the tone read before it, keep a stop's warning under an idle status once the DAC has closed, or let an idle status replace a newer Play's words.** `TestTheToneRouteChecksItsBodyThenItsFieldsThenThePlayer`, `TestTheToneRouteIsGuardedLikeEveryConsoleWrite`, `TestTheToneRouteAnswersTheTonesResultAlone`, `TestTheToneRouteRefusesALevelAboveTheCap`, `TestTheTonesLastErrorIsItsOwn`, `TestThePageStopsItsToneByItsRequestAlone`, `TestANavigationEndsTheToneAsItBegins`, `TestAPageTheCacheShowsAgainSaysWhatTheStatusSays`, `TestNoStaleStatusReadPaintsOverANewerTone`, `TestAStopsConfirmationKeepsTheLastToneItRead`, `TestAStopNotConfirmedGivesWayOnceTheDACCloses`, `TestTheToneBeforeARefusedPlayDoesNotPaintOverIt`, `TestThePlayerPageOffersNoDSDControl` and `TestEveryPlayerStatusFieldIsRenderedSomewhere` pin it, with cmd/bridge's `TestEveryToneWordIsWorded` and `TestTheTonesLastErrorIsItsOwn`.
- **The player bar's control routes (B634, `handlers_player_control.go`) refuse where no player is offered (no control wired, a public bridge, a host that is not Linux, a boot plan that lists none) before anything is read, asking neither the player block's Unread nor the managed settings; take one JSON object of at most 8 MiB, at most 20,000 paths of 4,096 bytes, each bound its own refusal; answer a command's record under the publication captured after it; and the event stream sends the player frame only where a player is offered.** **Don't take the console's lock or bridge.yaml's in a control route, write the config from one, or refuse a Stop over an unreadable player block.** → History-rules-admin-console.md
- **The console's byte routes, `/api/player/audio` and `/api/player/download`, take `/v1`'s guard while direct media is on at serve's start (`Deps.DirectMedia`, B1004 PR 3b), on the console's surface, which the legacy cutoff never refuses: 403 `library_held` with the library scope, 503 `policy_unavailable`, `X-Onebit-Error-Code` on every error, and a rendition id in `/v1/media-url`'s alphabet, the DSD compact tier's among them; with it off both answer as before, byte for byte.** **Don't let the cutoff refuse the console, take the compact tier's id with direct media off, or relay an upstream's two error headers while it is on.** The rules are `direct-media.md`'s; `TestTheConsolesByteRoutesAnswerAsTheBaseWithDirectMediaOff` and `TestTheConsolesByteRoutesRefuseAnEligibleOriginalOfAHeldLibrary` pin it.
- **The player bar's output (B634 PR 2, `static/player/output.js`) is this browser or the bridge's own player: every start of this browser asks one gate (audio.js's `requestStart`, output.js's `gateStart`), which goes on in the browser only where GET now says no player is offered, waits for that answer and for an epoch, refuses beside a bridge that sounds, and starts on a switch-out answered `done` now with `silence` above 0, a play its start defers asking that start's permit again; what playback does by itself asks it too (`continueStart`, `gateContinue`): a track's end and an error's retry on their start's permit, asked again, a skip, a repeat-one replay and a removed row's successor as a start, never displacing the reader's start, each asking when it runs whether this browser still means to play; every play the bar makes is `playEl`'s, marked, and a play with no mark is the browser's own, paused at once and asked of the gate as a fresh start, and one a pause has overtaken asks nothing; a load takes the marks and the protective pauses' count; while no gate is wired every start is refused; a refused continuation, a refused deferred start, a play the browser does not allow and a failure past its retry end the intent, a source the browser cannot use is its error's skip, under repeat one too, and Play over a failed track starts again; a census holds every sound source to the sites it names, each by its count; a barrier's latch ends with its operation; an operation, keyed by its epoch, its tab and its count and stored until its record resolves it, is never sent again, a refusal before admission ending its switch, a request 30 s old unconfirmed and its late answer unread, a stream record without its handover or left-out tracks completed by its read back; only the newest pick moves the output, across a reload too; a document that reads back another's operation takes it stopped; a switch to this browser that a reader's action in this document came after (`readerAction`, never a pause event) takes and starts nothing, and a refused switch to the bridge resumes nothing past one (B1015); a cancelled resume's wait ends the intent, an error's retry during the wait plays only on its admission, a failure past its retry ends the wait, and a source the browser cannot use marks it, its answer settling only whether that source's skip goes on, until a load or the skips' stop; a switch's end settles only what it shows, its moving words and a phase no other operation of the pick, lost or inherited, holds; the queue is read against `queueRev`, a pick by position waiting for it; the position is the anchor's own time and the least `received − X-Bridge-Clock` of the sampling generation's GET now samples.** **Don't start the browser but through the gate, play the element but through `playEl`, let a play with no mark sound, run a start while no gate is wired, keep a protective pause's count past a load or the intent past a refusal, add a sound source the census does not name and count, let playback go on by itself past `continueStart`, retry what this browser did not mean to play, make the lock screen's Pause a Play/Pause, release a barrier's latch on its request's promise, send an operation again, key one by its count alone, let a superseded switch move the output, read an answer past 30 s, complete a switch, or an edit but a delete, from a stream record, start a recovered handover, take a switch's handover or resume over a refused switch-in past a reader's action since it was sent, count a pause event as one, retry at once beside a resume's wait, keep a resume's wait past its retry's failure or its mark past a load or the skips' stop, let a resume's admission play the source that failed, let a switch's end change a phase or a line a newer operation shows or leave its own moving words, take an epoch from an answer, read the queue by its token, or take the clock's offset from a frame's arrival or a capture's `at`.** → History-rules-admin-console.md
- **A phone's bar is one row of its controls over its times' row, both times read-only either side of its 2px rail, its seek hidden, More laying out the rest; and what sits above the bar clears it as it renders** (2026-11-25, backlog B1021; 2026-11-29, CON025) **Don't hide a phone's times, show its seek (up to 768px) while the seek lands only at its change, which WebKit fires after no touch, or paint the rail with a seek's preview; size the bar's buttons for a finger by width alone, or lay the folded bar out in rows; place what sits above the bar by `--bar-h` alone, or let the drawer, the output menu or the queue panel reach under the bar or past the window; or let the A–Z rail scroll inside itself, stick under the shell's top bar or the list's head, stand in one column a short window cannot hold, jump from a tap that began on an empty letter, or keep where a pointer went down past the next pointerdown.** → History-rules-admin-console.md
- **In this browser a DSD row says that the bridge's player plays it, by its catalog way, and the album's count line says how many and points to Output** (2026-11-25, backlog B1021) **Don't call a converted row bit-exact, say from the catalog that the bridge's player can be chosen now, offer Download where its link is hidden, decide a row's playability in this browser but by the queue's own question (`resolvePlayable`), let a source this browser confirmed it cannot decode play again before the page reloads (its row's path and the variant its play names, a replacement at the same path and variant included), key one by anything but those, or leave a row it cannot play without a reason the page renders.** → History-rules-admin-console.md
- **Where no row of the edition an album shows plays on the output chosen, its Play, Shuffle and Add to queue are disabled, each naming the count line that says why** (2026-11-25, backlog B1021) **Don't leave an album's Play live where no row plays on the output in effect, or once this browser has confirmed its rows' sources undecodable (the page that started the play included), redraw the album on the output's pick alone or more than once a failure, give a control this disables its reason in a title alone, or admit an album's start but through the gate.** → History-rules-admin-console.md
- **An album whose folders hold the same songs shows one edition at a time: each a folder by the catalog's disc-folder fold, where a song repeats across them, the best the output chosen plays by default, with its own rows, count line, controls and stat line; Delete stays the album's, every file of every edition, its confirmation naming each edition it moves and each it leaves alone** (2026-11-25 and 2026-11-26, backlog B1023 and B1036) **Don't group an album's editions by anything but the catalog's fold (`dupes.discNumberForFolderName`'s rule, never the folder-art one, its white space and its letters' case Go's) or a song repeated across them by anything but its resolved disc and its name, rank them but through `playFor` and `resolvePlayable`, send a multi-edition album, or one whose catalog counts tracks its page does not show, to the bridge's player by its id or an edition as its folder, let a pick request the album again or redraw the route, remember a pick past a reload or a change of output wherever it is made, draw a picker for one edition, let Delete move less than every file of every edition, or a routed track or an SACD image's, let its confirmation leave out an edition whose files it moves or one it leaves alone, count an edition's files by its rows or say it deletes every edition, make a second Delete a pick or a redraw could leave live beside a request, or send a title's list or a row's path past the bridge's player's bounds from an album page.** → History-rules-admin-console.md
- **The bar shows the cover of what it plays, in both outputs: the bridge's heard entry's from its queue row, and this browser's track's own where its row states one, else its queue's; one painter keeps the image while its URL holds, the square itself no link since Now Playing (the opener over it opens `/now`) and the title the album's link, moving with the album** (2026-11-25, backlog B1021; 2026-11-30, CON025) **Don't fill a row's cover fields but in `hydrateByPath`, leave out the empty cover an album without one answers there, take a queue's cover over a row's own, rebuild the image on a render that changes nothing, keep a link on the album the bar has moved from, or keep refusing a cover that failed once the bar has moved to another.** → History-rules-admin-console.md
- **Wherever a coarse pointer is, at every width, the bar's controls and its opener, over the cover and the words where the bar is one row (on Now Playing the title's album link), its menu's picks and its queue's entries, the player's sections and crumbs, an album's controls and editions and the operator controls take a finger's 44px, 8px apart side by side and row to row, and the bar is one row of its controls, More laying out the rest in rows of the bar's own nodes by one template and one override, a short window's one row from 720px, and from 769px its words' column 104px at least (160px in a short window), its seek shown at a finger's 44px both ways, its format chip two lines at most in a box 9em wide and the bridge's volume, disabled while it is chosen, left out; the bar's, its panels', the sections' and the crumbs' hover paints wait for a pointer that hovers** (2026-11-25, backlog B1021; 2026-11-29 and 2026-11-30, CON025) **Don't size them for a finger by width alone, set a coarse floor a fine pointer alone meets, let a floor squeeze a child of the output menu below its words, lay the folded bar out in rows, build More's rows of anything but the bar's own nodes, let More call audio.js or output.js, put the extras beside the words in a short window from 769px, or every control in one row below 720px, lay More's rows out by two height blocks, let More's chip take the title's square or cut its text, size More's words' column by what its extras leave, hide More's seek from 769px or let it, or a time, shrink below a finger's width or its words, or paint those hover rules outside `(hover: hover)`.** → History-rules-admin-console.md
- **An album's head has a class of its own (`detail-album`), so its phone layout moves no other head: up to 640px the cover 132px beside the artist, wrapping inside its column, and the stat line, the editions, the count line and the controls across the head, Play its width; its editions one enclosure of separate buttons 8px apart** (2026-11-29, CON025) **Don't lay `.detail` out or give `.detail-head`'s box away but by the album's class, let a word of the artist's name run past its column, join the editions into one button, or move Play, Shuffle, Add to queue or their reason out of the box a pick repaints.** → History-rules-admin-console.md
- **A player link on a page with no player view (the bar's title and opener on an operator page) is the boost router's, which swaps its page in with one history entry, the audio element playing on; with boost off it is the browser's own load; where a player view renders, the router leaves a player link to boot.js and writes the outgoing player's place before it takes a click, whichever listener hears the click first** (2026-11-29, backlog B1061; CON025) **Don't push a route where no route renders, prevent such a click's default in boot.js, let boot.js and the router both push, or let a link's route or the page's place rest on which listener hears the click first.** → History-rules-admin-console.md
- **Now Playing is a player route, `/now`, in all three parties of the route contract: its view is its heading, one crumb back to the player page the reader came from (Albums after a cold load or a boost from an operator page, never an operator page) and, while the bar is hidden, Nothing playing; player.css lays the bar's own nodes out as the page, keyed on the name route() gives its view (`#player-view[data-view="now"]` in the body's `:has()`), no folded bar but every rule of the bar's controls holding: the bar fixed in the content well below the head and under the shell's top bar, main's inset and the menu's and the queue's offset plain values of its own, More and the opener not drawn; the bar's one new node, the opener, a player link to `/now` built once, covers the cover and the words where the bar is one row and the cover alone in the three zones, the title the album's link but where the opener covers it, there its words out of the accessibility tree, and the link one element the renders keep and move with the album; the bar's focus is the console's focus owner's (the next bullet), the open queue closing as the focus leaves it and hearing Escape from what holds it; and the menu and the queue close on a click heard on its way down, the phone's hamburger's too, and at pagehide** (2026-11-30 and 2026-12-01, CON025) **Don't key Now Playing on a body class or on anything a boost leaves behind, record it onto a trail or make an operator page its crumb, add a second control or move or copy a node for it, size the bar there by `--np-bar-h` or `--player-bottom-inset`, lower a coarse floor there, leave the menu, the queue or More open across its entry or exit or past pagehide, call audio.js or output.js from it, carry a pick in its address, build the title's link again while it stays one, keep the queue open once the focus has left it, take the `/` key there, or hear the click outside the panels after what it lands on.** → History-rules-admin-console.md
- **The console's keyboard focus has one owner, app.js's `focusOwner`, published as `window.BridgeControls.focus` and reached by the player through ui.js: the focus stays where the reader put it; a change that takes the element holding it (removes, hides, folds or disables it) sends it once, at the change's end, to the nearest standing place its regions name (the bar's chain, the output menu's Output, the open queue's same action of the same entry, found by its id, else the panel, the crumb's and the toolbar's same key, a pending pairing card's), past them the player's heading, else main's h1, and inside an open modal dialog its first live control; a focus the reader left, before a change began included, stays nowhere, and an enable that finds its control still focused ends its hold; route() gives a page entered from a list's filter, or one that does not draw the search field, its heading before it tells the bar, while a redraw at the URL its entry held keeps a focus its rendering keeps (the bar's, the shell's, a control's `setDisabled` is to give back) and a list filter's draft, selection and pause; and every site the console ships that moves, takes or strands the focus is the owner's or listed, with where a focus taken there goes** (2026-12-01, backlog B1093) **Don't focus or blur an element but through the owner's `move`, change what holds the focus outside a settle (`settled`, `keepFocus`) or settle before the change has ended, keep a second record of a claim or a second listener on the focus, give the focus to a disabled or boxless control, pull back a focus the reader left, read the browser's move off a disabled control as the reader's departure, keep a hold past an enable that finds its control focused, leave the focus under the open queue, move its focus in a redraw to another entry's control or find its entry by its row, keep a list filter's focus past a redraw of its own page or the search field's on a page that does not draw it, drop a filter's draft at a redraw of its own entry or carry it into another's, move a focus its rendering keeps on a redraw at the URL its entry held or keep one route() draws anew, one with no box or the body but for a control `setDisabled` is to give it back to, or tell that redraw by its history entry alone, follow the layout by the one-row query alone, let route() tell the bar before its heading has the focus, settle a view or a node its route no longer owns, answer a dialog's request in an opening it was not made in, or ship a focus site testdata/focus_sites.txt does not list with its reason.** → History-rules-admin-console.md
- **The bar's reasons are words a finger reaches: the output menu's line of what the bridge's player does not do, which Shuffle, Repeat, Mute, the volume and the seek name while it is chosen; the queue panel's line while its queue is read again, which the entries it disables name; and the DAC's details in the bridge's pick while it plays** (2026-11-25, backlog B1021) **Don't give a disabled control of the bar its reason in a title alone, leave a control naming the menu's line once this browser is the output, or write the DAC's details over the pick's line.** → History-rules-admin-console.md
- **A phone's text is 15, 14 and 12.5px whatever the pointer; below 1024px the shell's gutter is main's side padding, so the tablet band ends where the content begins; no narrow page runs sideways** (2026-11-25, backlog B1021) **Don't shrink a phone's intro below its tokens, pad main below 1024px by another number than `--shell-gutter`, give a narrow one-column grid a bare `1fr`, or let a select, a switch's badges or a table run a phone's page sideways.** → History-rules-admin-console.md
- **A list keeps the reader's place in its own history entry and is its page's one scroll writer, and its name filter narrows the list in place** (2026-11-26, backlog B1021) **Don't push a new entry from a crumb whose page is an ancestor in this tab's history, go back to one that no longer holds the URL its trail recorded, or keep that record in a page's memory alone or write it only with a place; apply a place to another URL, write a place into an entry it was not measured on, while a route is rendering or before a load's rows stand, or let a second writer scroll a list that restored; let an answer page on, scroll, retitle, subscribe or keep an edition for a page its route no longer owns, a failure paint there or over a newer render of its entry, or a list's Clear act there; read an abort that ends an error's body as a failure; restore a window past its first row without its first page's rail, leave a re-based one without a way to its first row, re-base a whole collection or find its row by offset where its id is there, or arm a sentinel the list does not hold; rebuild the filter's field as its filter changes, let a callback of a body the filter replaced act, filter a page rather than the list, keep filtered rows in the catalog's own slices, let a pause outlive its route, or let a later rule override the field's coarse-pointer floor.** → History-rules-admin-console.md
- **Every album sort has its rail, keyed as the sort orders its rows and drawn by the kind the server names beside its buckets (letters, years, dates); where any pointer is coarse it is a finger's column, which a touch or a pen scrubs** (2026-11-26, backlog B1021) **Don't draw a rail whose entries are not the sort's keys, weight a band by its count, show the century on some bands and not others, file a year outside 1000-9999 anywhere but `?`, file Recently Added by any calendar but the reader's, jump from an empty entry or twice for one tap, let any pointer but a scrub's owner start, take over or move it, let a scrub's click jump again or stay owed past the next pointerdown or keydown or a second, empty a jump's list without keeping its height until its rows land, let a scrub's jumps write a place before its lift, let a rail a filter has replaced take a scrub, append a frame to a page its route no longer owns, or size the rail by width alone.** → History-rules-admin-console.md
- **A Check now whose request fails shows its error in the Updates panel's Last error row and leaves every other row as the last status rendered it; `renderUpdateTile` is handed only a whole status** (2026-11-04, backlog B720). `renderUpdateTile` writes every row from the status it is given, and the Check now click's catch handed it the error alone (`{lastError}`), so a request with no answer or a non-2xx one hid Roll back, Install and the Held update and Rollback rows and read "check failed" and "Last check: never"; the stream sends an updates frame only when the status's bytes change (the SSE diff-suppression bullet above), so nothing put them back while the status stood. The catch calls `showUpdateCheckFailure`, which writes "Check now failed:" and the error, through `escapeHTML`, into the Last error row, reveals its label and touches no other row; the next status rendered, from an updates frame or the next Check now's answer, writes that row from what it carries, and no timer clears it. A poll that fails upstream is not this path: the handler answers 200 with the post-check status, whose own `lastError` renders whole. **Don't hand `renderUpdateTile` a partial status, or count on a next frame to put a row back.** `TestACheckNowThatFailsKeepsTheRowsTheLastStatusRendered` (under node, where node is installed: the real click, through the console's API, and the real stream) and `TestACheckNowThatFailsRendersNoStatus` pin it.
- **While update checks are off the Updates panel and the Jobs card say "update checks off" and offer neither Install nor Check now, from the status's `checkEnabled` (the card from `/api/jobs`' `updates.checkEnabled`, its Check now found by the id its button has in jobs.html, `jobs-upd-check`, the card's one id not `job-upd-*`), and both routes answer 409 `update-checks-off`, Roll back and the Rollback and Probation rows being none of the switch's; the settings GET and PATCH carry `updateCheckEnabled` resolved, only off written, the updater told once a save that changed it is published and never after one that failed (`Deps.UpdateChecksSwitched`), the Settings form's save of it redraws the panel from a whole status it reads, an off is asked of `Deps.UpdateChecksOffSave` before the console's lock, its hold let go once the updater is told, its refusals 409 `marker-locked`, `update-checks-off-refused` and `update-checks-off-unchecked` (a backup that did not answer, or an install marker that could not be read beside a backup or a failed lookup of one, each in words of its own) and a stop of its wait 503 `stopping` in words that claim no cause, an off whose switch another save turned on after the PATCH's look is 409 `update-checks-changed` (`lockSettingsWrite`), each saving nothing, a failed save of an off that got no answer says the off may not have been saved and to check the switch once the bridge answers, claiming no cause (`updateChecksOffLost`), an off waiting for a `bridge update`'s swap is saved after it, but on the bridge's Windows service, which that swap stops, where an off behind another process's install is refused at once (409 `marker-locked` in words of its own, backlog B831), which every text that says what such an off does says, and every claim that the rollbacks run with the checks off says what the key costs a release from before the switch** (2026-11-09, backlog B761's PR 1, the off's ask its round 3, its words its rounds 4 and 5; the updater's rule is `config-lifecycle.md`'s B761 bullet). **Don't offer Install or Check now for a status whose checks are off, hide the card's Check now by an id jobs.html does not give it, read a status without `checkEnabled` (an older bridge's) as off, tell the updater before the save is published, or answer the switch's refusal as an install failure; and don't ask the install marker's lock under `Server.mu` or in the holder's turn, save an off its ask refused, say the rollbacks run with the checks off without the key's caveat, claim a cause in the words of a save stopped or unanswered, say of Windows as a whole what the bridge's Windows service does, or name backlog B831 as open.** `TestTheSettingsCarryTheUpdateCheckSwitch`, `TestTurningUpdateChecksOnWritesNoKeyAndTellsTheUpdater`, `TestTheUpdateEndpointsAnswerTheSwitchsRefusalWithItsCode`, `TestTheSettingsPageSaysUpdateChecksAreOff`, `TestTheJobsCardCarriesTheUpdateCheckSwitch`, `TestTheUpdatesPanelScriptSaysUpdateChecksAreOff`, `TestAnOffOfUpdateChecksIsDecidedUnderTheInstallMarkersLockFirst`, `TestAnOffTheInstallMarkersLockOrItsDecisionRefusesSavesNothing`, `TestAnOffWhoseSwitchWasTurnedOnSinceItsLookIsRefused`, `TestTheConsolesSavesSayAnOffThatGotNoAnswerMayBeLost`, `TestEveryTextSaysTheWindowsServiceRefusesAnOffBehindAnotherProcesssSwap`, cmd/bridge's `TestTheConsolesOffBehindAnotherProcesssInstallOnTheWindowsServiceIsRefusedAtOnce` and `TestEveryRollbackClaimOfTheSwitchSaysWhatTheKeyCosts` pin it; `TestTheUpdatesPanelShowsUpdateChecksOff` and `TestAnOffThatGotNoAnswerIsSaidMayBeLostOnlyThen` run the console's script under node, where node is installed.
- **The console says what it does with a WavPack or Monkey's Audio file in the words it already uses, and hides none from the operator** (2026-11-06, backlog B489): the web player lists them, each row with its Download link, and plays none (`playNone`, "Not playable in a browser", as for any format no browser plays), the library browser's rendition badge says it is served as it is (`wavpack_ape`), the dashboard's composition counts them and says who lists them, as `bridge scan`'s summary line does: earlier versions of the app and DLNA renderers leave them out, and the console lists them and offers their download, marked not playable in a browser (round 5: both said the console's player left them out), the coverage and sweep lines count them apart, and an upload takes a `.wvc` as a companion of its track. The console is no `/v1` client: it reads every format, whatever `X-Bridge-Formats` gates (`wire.md`). **Don't hand a browser either format, leave the rows out of an operator's count, or say the console leaves them out.** `TestNoBrowserPlaysWavPackOrMonkeysAudio`, `TestAWavPackOrMonkeysAudioFileSaysItIsServedAsItIs`, `TestTheCompositionSaysHowManyWavPackAndMonkeysAudioFilesTheLibraryHolds`, `TestTheCompositionNoteSaysTheConsoleListsWavPackAndMonkeysAudio`, `TestScanSaysHowManyWavPackAndMonkeysAudioFilesItHolds` and `TestAWavPackCorrectionFileIsUploadedBesideItsTrack` pin it.

- **A no-barrier recheck that disproves VERIFIED invalidates the Jobs cache through its veto stamp while step and hold permit it; a skipped stamp is reported separately from the successful veto. The uncached list reads it immediately; the card can retain its old reading until TTL expiry or a folder change. Admission refusal with `WriteNone` says verification did not start, with its reason; a busy cancellation that wrote INCOMPLETE keeps its write outcome.** (B653 PR 1 rounds 12 and 13). → History-rules-cli-serve.md

- **A pairing request reads the endpoint list its QR carries before it takes the console's lock and writes a token, on the request's context, and looks at that context again once it holds the lock: one that ends while its list waits returns before the lock, and one whose context has ended when the handler acquires `Server.mu` performs no credential mutation; neither answers** (2026-11-23, backlog B997 and its second round). **Don't read the list under `Server.mu`, after `Auth.Mint` or `Auth.Rotate`, or with no context, hand `pairAlternates` the provider, or write a credential before the look under the lock; and don't promise that every cancelled request writes nothing: `Auth.Mint` and `Auth.Rotate` take their own lock and persist with no context after that look.** → History-rules-admin-console.md

- **A panic of the endpoint list's provider has exactly one reporter, decided by one claim: the provider's goroutine claims the answer for the caller as it hands it over, and the waiting caller claims it for the goroutine as it stops waiting at its context's end; whichever comes first decides** (2026-11-23, backlog B997). **Don't decide the log by the context at the recovery, return from the wait at the context's end without the caller's claim, read the stack anywhere but at the recovery, or log a panic without its value.** → History-rules-admin-console.md
