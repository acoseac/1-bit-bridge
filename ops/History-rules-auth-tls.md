# Long form: the entries of `.claude/rules/auth-tls.md`

> The long forms of the entries of `.claude/rules/auth-tls.md` that keep one, begun on 2026-12-22 (backlog B1464). **These entries are still binding.** The rules file keeps each such entry as one line ending `→ History-rules-auth-tls.md`; change an entry here and its line there in the same commit. Each `##` names the section the entries are in.

## Auth, pairing, TLS and security posture

- **The bridge's own data directory is never served as library content, by two checks of one type, `fsutil.DataDir`. `Names` compares spellings, case folded on Windows, and on macOS unless the folder that holds the data directory tells it apart (read once, with the identity), and never asks the disk: everything that names library content asks it (the Resolver's `Resolve`, `SplitRoot` and `ResolveChecked`, the listings, the scan's walks and the watcher (`scanner.md`'s B1464 bullet), an upload's destinations). `Check` compares the identity of each folder (`os.SameFile`) from where a path resolves up to the data directory or to a root, and is asked only where a file is about to be read or written: `ResolveChecked` after its stat, the loopback track route and the player's open (each before the open and after it), the DLNA file route for a source, an upload's create, commit and each rename (each once the check asked first has passed), and a companion file that is a link. Serve and `bridge scan` take the identity once, right after the store is open, and do not start without it. A path in it answers as a missing one (404 `not_found`; the player's `outside_library`), a lookup that fails keeps its own error, a root strictly inside it is served by its own name alone, and a root that is it serves nothing, which the layout's warning says (`cli-serve.md`'s B884 bullet)** (2026-12-22, backlog B1464). **Don't ask the disk from `Names` or from what only names a path, ask `Check` anywhere but where a file is about to be read or written, answer a failed lookup as inside or as outside, build a Resolver, a Scanner or an upload Manager in production without the data directory, or check a rendition the bridge opens by the path it stored (`serveVariant`, the DLNA file handler).** → History-rules-auth-tls.md

*By name.* `DataDir.Names(root, path)` says whether `path`, reached through the
library root `root`, is the data directory or below it, comparing cleaned
absolute spellings (`filepath.Rel`; case folded by `Rel` itself on Windows, and
by `below` on macOS unless the folder that holds the data directory tells it
apart). It asks no disk: it cannot fail and cannot wait, so what only names a
path never hangs on a mount that stops answering. The root decides for a root
strictly inside the data directory (an inner root): a path reached through an
inner root is not in the data directory, and the same folder reached through the
root around it is, so no list of inner roots is kept and nothing is rebuilt when
the roots change. A root that is the data directory is not an inner root.

*The case of a name on macOS.* `IdentifyDataDir` asks the folder that holds the
data directory, by its configured spelling, how it compares names (`FoldingIn`),
once. Where it tells case apart (`CaseSensitive`) names are compared as they are
spelled; where it folds case, or cannot tell, they fold (`DataDir.folds`), for
`Names` and for the roots of `Check` alike. So on a volume that tells case apart
a music folder `State` beside the data directory `state` is library content. One
answer stands for the whole path: a folder further up that is spelled in two
cases, on a volume that folds case, is then two spellings, which the check by
identity takes for one and the check by name does not. A `DataDir` built from
its name alone folds on every Mac volume. Linux and Windows ask nothing.

*By identity.* `DataDir.Check(path, roots)` resolves the path's links
(`fsutil.ResolveLinks`) and walks up from there, comparing each folder with the
data directory's identity, and ends at the data directory (`ErrInDataDir`), at a
root (nil) or at the volume's top (nil). A root inside the data directory is
compared where the data directory itself resolves. So a link or a junction into
the data directory, a root or a data directory configured through a link, a
Windows short name, a trailing dot and another case are caught, and a link from
one inner root to a file in another is served. A lookup that fails is returned
as it is, neither inside nor outside: `ResolveChecked` passes it on, so
each route answers as it answers any stat that fails, 500 `internal`. Two callers
do not tell it apart, and refuse: the player, asking again after its open,
answers `outside_library`, and the DLNA file route, asking about a source,
answers 404.
`IdentifyDataDir` reads the identity once; serve and `bridge scan` call it right
after the store is open and end their start when it fails, in a line that names
the setting (`dataDir`) and no path. A `DataDir` built from its name alone, as
the commands that only read the index build it (`bridge analyze`, the transcode
commands), passes every `Check`.

*Where `Check` is asked.* `ResolveChecked`, after its stat, which every route
that reads a file by its library path asks. The loopback track route, after each
of its two containment checks, on the path it resolved (404 `not_found`; a link
that leads out of every root stays the containment check's 403). The player's
`openInside`, on its two resolved paths (`outside_library`). The DLNA file
route, before the open of a source (404): never for a rendition, which the
bridge opens by the path it stored and which may lie in the data directory
(`upscale.variantsDir`'s default is `<dataDir>/transcoded`). An upload's create
(its staging and every declared destination) and its commit, each refused whole
before anything is written, 404 `not_found` in words that name no path, and
each file just before its rename, which fails that file alone, with a reason
that names no path either (`fsutil.ErrorWithoutPath`); a destination whose
folders are not there yet is judged by the nearest one that is, and a root
inside the data directory that is not made yet, reached by its own name, is not
judged by the folder above it, so it takes its first upload. Each of the three
asks only once its first check has passed (the root guard at the create and the
commit, `AssertRootContains` before a rename), whose answer the caller gets:
both in one `cmp.Or` are both evaluated, and an upload already refused looked at
the disk for the data directory. And a companion file that is itself a link
(`scanner.md`'s B1464 bullet). Making a rendition from an indexed file is not
among them.

*Why the disk is asked in so few places.* The first design asked it on every
use of a path, `Resolve` included, so a data directory or a root on a mount that
stopped answering held what only names a path: the DLNA index's build, the
player's `Resolve`, a scan in progress. Bounding those looks added a case each
time (a verdict gone stale once a mount returns, a setter that can fail halfway
through a root change), so the check by name took them over.

*What it leaves.* A listing goes by the name alone, so it names a link into the
data directory, with its size and time, and nothing serves what it leads to; a
root that is a link to the data directory still answers `/v1/stat`. `/v1/health`
and the manifest name every root as before. An inner root that is itself a link
to another place in the data directory is refused, and so is one configured
through another spelling than the data directory's, unless by the path the data
directory resolves to. The doctors' counts of what the watcher would hold
include a data directory inside a root, which the watcher leaves out.

*The wiring.* Serve gives the one `DataDir` it identified to the Resolver
`api.New` builds, which every reader of serve's shares, to its Scanner and to its
upload Manager (`WithDataDir`, `SetDataDir`, `upload.WithDataDir`), `bridge scan`
to its Scanner. `TestEveryProductionReaderOfALibraryIsGivenTheDataDirectory`
holds the list of every production construction, and of every call that gives
one, by the syntax tree: a new one joins it.

`TestNamesComparesSpellingsAlone`, `TestTheZeroDataDirHoldsNothing`,
`TestIdentifyRefusesWhatIsNoDirectory`,
`TestCheckKnowsTheDataDirectoryThroughALink`,
`TestCheckKnowsAnotherCaseWhereTheVolumeFoldsIt`,
`TestTheDataDirectorysNamesFoldAsItsFolderDoes`, `TestCheckEndsAtARoot` and
`TestCheckReturnsALookupThatFails` (internal/fsutil);
`TestADataDirectoryInARootAnswersAsMissing`,
`TestADataDirectoryThatIsNotThereIsStillNamed`,
`TestALinkInARootIntoTheDataDirectoryAnswersAsMissing`,
`TestARootInsideTheDataDirectoryIsServedAndItsLinksIntoTheRestAreNot`,
`TestARootThatIsTheDataDirectoryServesNothing` and
`TestTheFenceFollowsTheRootsSetRootsSets` (internal/fs);
`TestTheRoutesServeNothingOfTheDataDirectoryInARoot`,
`TestTheRoutesServeNothingThroughALinkIntoTheDataDirectory`,
`TestTheRoutesServeARootInsideTheDataDirectory`,
`TestTheRoutesServeNothingOfARootThatIsTheDataDirectory`,
`TestAFailedLookupKeepsItsOwnError`,
`TestARenditionInTheDataDirectoryIsStillServed` and, on Windows,
`TestTheRoutesServeNothingThroughAJunctionIntoTheDataDirectory` and
`TestTheRoutesServeNothingOfADataDirectoryConfiguredThroughAJunction`
(internal/api); `TestAnUploadWritesNothingIntoTheDataDirectory`,
`TestAnUploadReachesARootInsideTheDataDirectoryByItsOwnName`,
`TestAnUploadsFailedLookupKeepsItsOwnError`,
`TestAnUploadItsFirstCheckRefusesAsksNothingMore`,
`TestACommitIntoTheDataDirectoryIsRefusedWholeAndRenamesNothing` and
`TestACommitFailsAFileWhoseDestinationMovesIntoTheDataDirectoryBeforeItsRename`
(internal/upload); `TestTheLoopbackRouteServesNothingOfTheDataDirectory`,
`TestAFileSwappedIntoTheDataDirectoryIsNotServed` and
`TestALookupThatFailsIsTheLoopbackRoutesOwnError` (internal/dlna);
`TestTheResolverOpensNothingOfTheDataDirectory` and
`TestAFailedLookupKeepsItsOwnReason` (internal/player/library); and cmd/bridge's
`TestResolveAndScanAskTheDiskNothingMore`,
`TestAnotherSpellingIsRefusedWhereItIsServed`,
`TestServeRefusesToStartWithoutTheDataDirectorysIdentity`,
`TestServesLoopbackRouteServesNothingOfItsDataDirectory` and
`TestAPublicBridgesConsoleUploadsNothingIntoItsDataDirectory` pin it. The
record is `ops/engineering-log/2026-12/2026-12-22-b1464--fix-b1464-datadir-not-served.md`.

- **A check that asks only whether a session still holds, the live feed's, goes through `adminauth.Store.CheckSession`, which shares `ValidateSession`'s one locked lookup (the file read again whenever a stat says it changed, the refusals, both limits, the clock read after the file) and leaves a session that passes as it was: its `LastUsedAt`, what waits to be written and the debounce** (2026-12-27, backlog B1792). **Don't give the passive check a lookup of its own, let it record activity or mark the store dirty, or read the clock before the file.** → History-rules-auth-tls.md

*Two entries, one lookup.* `ValidateSession`, which the console's session
middleware asks of every request, is use of the session. `CheckSession` is not:
it only asks whether the session still holds. Both are `lookupSession`, told by
`activity` which of the two it is, so they refuse the same sessions for the same
reasons: an empty token or a session the store does not hold
(`ErrSessionNotFound`), one past a limit (`ErrSessionExpired`: the session goes,
and the store's next write carries that), and any session while the file does
not read (`ErrStoreUnreadable`: the session stays). Both take the store's mutex
once, and read the file again first whenever a stat says it changed, so a
sign-out's marker is taken by whichever of them comes first. A missing file ends
nothing, for either.

*What a check that passes leaves alone.* `CheckSession` returns before the
session is dated, before `sessionsDirty` is set and before the debounced write.
So the feed's checks extend no session: the 24-hour limit counts on from the
last request. The check marks nothing to be written and starts no flush window,
and an activity date that waits to be written goes on waiting.

*The clock after the file.* For either entry both limits are judged by a clock
read once the file has been, so they hold when the decision is made, however
long that read took.

*What it costs.* One stat while the file has not changed, as for a request.

*A clock for tests.* `OpenStoreWithClockForTest` opens a store on the test's
clock from before its load, which reads it too. Production code never calls it.

`TestBothSessionChecksAnswerAlike`, `TestASessionCheckReadsItsClockAfterTheFile`
and `TestACheckThatIsNoActivityLeavesTheStoreAsItWas` (internal/adminauth);
`TestTheLiveFeedsChecksAreNoActivity`, `TestTheLiveFeedEndsPastTheIdleLimit` and
`TestTheLiveFeedEndsPastTheSevenDayLimit` (internal/admin) pin it. The record is
`ops/engineering-log/2026-12/2026-12-27-b1792--fix-b1792-live-updates.md`.

- **A token that can only add music (`auth.UploadStore`, made by `bridge pair --upload-only`) is never written to `tokens.json`; its own file, `upload-tokens.json`, is read at every check, and unreadable it refuses every one of them** (2026-12-30, backlog B2023). **Don't put one into `tokens.json` under a field an older bridge does not know, answer a check from memory or a last good copy, write the file without its lock or a last use into it, let a snapshot carry it, or count or take such a token as a paired device's.** → History-rules-auth-tls.md

*A store of its own, not a mode of `Store`.* `auth.Store` answers from memory,
reads `tokens.json` again only when its size or its time moved, keeps the last
good copy while the file does not read, and writes when a token is used. For a
phone each of the four is right: a file that a root command left unreadable
unpairs nobody. Here each of them lets a revoked token go on.

*A file of its own.* A row of `tokens.json` with a mark that says "upload only"
is a whole device to every bridge that does not know the mark: an older program
put back on the machine, or one that restores the backup. So the two kinds never
share a file. An id here begins with `up_` (`IsUploadID`), a device's is hex
digits alone, and a row without the prefix makes the file a damaged one.

*Every check, look-up and list reads the file, and there are three answers.* This
token; no such token (`ErrNotFound`, also where there is no file); or
`ErrUploadTokensUnreadable`, for every token, one that was good a second ago
included: the file cannot be read, holds no JSON list (no byte, or `null`, which
Go reads into a slice without an error), or one row of it is wrong, an id without
the prefix, a hash that is not 64 hex digits, a grant that is not 1 to 64 of
`A-Z a-z 0-9 _ -`, an id or a grant twice (`parseUploadTokens`). No writer
rewrites such a file. Whole again, it works at the next check with no restart,
and a damaged one stops neither serve's start nor a device.

*Make and revoke are the only writers.* `change` takes the kernel's lock on
`.upload-tokens.json.lock`, reads, changes, stages, renames and lets go, so
nothing comes between a read and its rename. The bounded wait for the lock is
`fsutil.WaitLock`, which `adminauth`'s store uses too; what follows without it is
each store's own. Here nothing is written: not where another holds it past the
wait (`ErrUploadTokensBusy`), and not on storage that grants none
(`ErrUploadTokensNoLock`; ENOLCK can stand beside a holder). The console's store
goes on there, but two writers without a lock can put a revoked token back. A
last use would be a third writer, so none is kept and the lists show a dash.

*One token for a grant.* The grant is the word of whoever asks for the token. A
make for a grant that has one replaces it in the same write, so a crash leaves
the old one or the new one and never two. A call names one grant: of two
`--grant` Go's flag package keeps the last, and the first one's token would
stand while the command answers 0, so `bridge pair --upload-only` and
`bridge token revoke` refuse a second one, the same word twice included
(`refuseSecondGrant`). Revoking the last token leaves `[]`: `null` would refuse
every one from then on.

*Nobody's phone.* What counts the paired devices or hands on their ids reads
`tokens.json` alone: the device count, the updater's gate in serve and in
`bridge update`, the checklists of the console and the doctor, and the
retention's live ids, where one id too many turns an empty list, which reaps
nothing, into one that reaps every device.

*In no snapshot.* `buildBackupSources` and `buildRestoreTargets` leave the file
out, for a restored one would let a token work again that was revoked since;
`docs/backup.md` says what follows from it.

*In the console* (`internal/admin/upload_tokens.go`) `tokenRows` builds the rows
of the Devices page and of `GET /api/tokens` alike, the devices whole where the
other file does not read. Every route that takes an id asks `IsUploadID` first,
and a rotate or an expiry of such a token is a 409 `revoke-only`.

`TestEveryCheckReadsTheUploadTokensFile`, `TestAnUploadTokensFileIsJudgedWhole`,
`TestAnUploadTokensFileThatCannotBeReadRefusesEveryToken`,
`TestTwoWritersOfTheUploadTokensLoseNothing`,
`TestNoUploadTokenIsWrittenWithoutTheLock`,
`TestATokenForAGrantThatHasOneReplacesIt` and `TestTheTwoKindsOfTokenNeverMix`
(internal/auth); `TestNoRouteTakesATokenThatCanOnlyAddMusic` and
`TestNoPairingTakesATokenThatCanOnlyAddMusic` (internal/api);
`TestAFileOfUploadTokensThatCannotBeReadHidesNoDevice` and
`TestTheConsoleNeitherRotatesNorExpiresAnUploadToken` (internal/admin); and
cmd/bridge's `TestWhatReadsTheDevicesHearsOfNoOtherToken`,
`TestADamagedFileOfDevicesStopsNoUploadToken`,
`TestTokenRevokeTakesOneGrantACall`, `TestPairUploadOnlyTakesOneGrantACall` and
`TestARestoreBringsBackNoRevokedUploadToken` pin it. The record is
`ops/engineering-log/2026-12/2026-12-30-b2023--fix-b2023a-upload-token.md`.
