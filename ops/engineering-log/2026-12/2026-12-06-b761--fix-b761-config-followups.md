## 2026-12-06 — B761: a portrait the Deezer switch refused is fetched once it is on

Branch `fix/b761-config-followups`, from main c7da3aa1 (903f63d5 an ancestor). Commit 61c90aad
holds the tests beside names-only stubs and seams with main's behaviour (the proof of the reds),
513a72d4 the fix, 88ed4f5f a fix to one test's fixture, the commit after it this record. The
item's other parts shipped in #1439 and #1446; an earlier attempt at this one
(`feat/b761-deezer-requeue`) never merged, and its two failure cases, a sixth attempt across a
sibling's restart and a valid name lost beside a blank one, are this change's acceptance tests.

### The defect

With only `enrich.deezerEnabled` off, the text path (`resolveArtist`), the skip after a release
miss (`markSkipped`) and the fingerprint path (`fetchRecoveredArtistImage`) stamped the track and
dropped the lookup the switch refused; `enriched_at` then kept the row out of every batch, so no
switch-on, restart or scan brought the portrait back, only Retry missing, and the route answered
`no_image` for those artists.

### The design

Migration v63: `tracks.deezer_pending_query` (each distinct name and its key, `artistNameKey`,
`ArtistImagePathByName`'s own normalization), bound to `deezer_pending_mbid` and to
`deezer_pending_size` and `deezer_pending_mtime_ns`, the file the stamp read, so an older binary's
stamp moving the artist or its upsert of a changed file leaves a claim no reader takes and every
open drops; `idx_tracks_deezer_pending` over the claimed rows; `deezer_portrait_attempts`, one
account per artist and key (failures in a row, next due time, done). The stamp merges a pass's
outcomes in `MarkEnriched`'s own statement. One rule decides every lookup (`portrait`): the cached
files, the switch, the account, then Deezer. Each enabled turn runs one page of claims after its
batch (`turn`, `runPortraits`), each row settled at the version, artist and claim it was read
at. Serve's console save wakes the enricher through the live config's `Changed`, its turns begun
once the holder has landed. The route answers 202 for a kept lookup under five failures while both
switches are on.

### Red first

Each leaf alone, `-count=1`, the tags, at 61c90aad (stubs with main's behaviour), every prediction
written before the run (`.tmp`, not tracked):

| Leaf | First failure |
|---|---|
| `TestDeferredPortraitRunsWithoutManualRetry/{text,skipped,acoustic}` | deferred portrait missing after enabled turn: Deezer asked [] |
| `TestDeferredPortraitMigration/upgrade` (`fresh`, `reopen` alike; `partial` names `deezer_pending_mbid`) | tracks.deezer_pending_query absent after upgrade |
| `TestDeferredPortraitSurvivesRestart` | canonical portrait search missing after reopen: Deezer searched [] |
| `TestBlankPortraitNameLeavesValidNameEligible` | valid portrait query lost after blank name: B/2.flac waits by [] |
| `TestPortraitRetryBudgetSurvivesSiblingRestart/{search_redirect,image_redirect}` | sixth portrait attempt after reopen: 6 search(es) before the reopen, 12 after |
| `TestDeferredPortraitOutcomes/cached`, `miss`, `transient`, `cancel`, `other_name`, `fairness`, `restamp` | cached portrait still queued; terminal name searched again; lookup retried before deadline; cancelled lookup lost; other name cleared pending query; later artist starved; text: restamp lost backed-off claim |
| `TestStalePortraitCompletionKeepsReplacement/{changed,reinserted}`; `v62_writes` | the page read 0 claim(s) (its prerequisite: no claim on main); no such column: deezer_pending_query |
| `TestArtistImageWhilePortraitDeferred` | artist-image returned 404 no_image, want 202 pending |
| `TestServeResumesDeferredPortraitOnSettingsSave/direct`; `deezer_last`, `enrichment_last` | deferred portrait missing after enabled turn; published switch-on did not wake portrait work: 0 notification(s) |
| `TestArtistCacheHitUsesCanonicalNameForDeezer` (adapted to a clock) | Deezer searched both siblings before the failed fetch's backoff ended |

The sibling count was predicted as 8 after the reopen and was 12 (three requeued rounds, not one).
`TestAPortraitComesBackAfterDeezerOnAndRetryMissing`, rewritten over legacy rows with no claim,
passes on main, as it must.

Green at 513a72d4: after a restart that drops every cache, one turn searched "Dawn" (no match)
then "Dawn Chorus" (the portrait), each once, one picture request; the siblings made exactly five
attempts, none after the reopen, none at the refused host; the stale completion left the
replacement's claim, the same artist and name included.

### Controls

From 513a72d4 (C5 again from 88ed4f5f), each an exact-once edit restored from memory, `git status`
clean after each; every one red as predicted but where noted.

| Control | Red |
|---|---|
| C1 the text path records nothing | `RunsWithoutManualRetry/text`, `/skipped`; `/acoustic` green |
| C2 the skip's stamp drops the claim | `/skipped` alone |
| C3 the fingerprint path records nothing | `/acoustic` alone |
| C4 the page only after a batch that found work | all three legs; `SurvivesRestart` |
| C5 the blank-name guard, both layers | valid portrait query lost after blank name: C/1.flac waits by ["Valid Name" ""] |
| C5a, C5b one layer each | green: the other layer holds (two layers) |
| C6 a terminal account read as live | sixth portrait attempt after reopen: 5 before, 6 after (both legs); `Outcomes/miss` |
| C7 a transient failure settles its name | `Outcomes/transient`, `/other_name`, and `/cached` (predicted green: its second half backs off first) |
| C8 the settle without the row's version | stale completion cleared replacement query (`changed`, `reinserted`) |
| C9 serve's wake answers nil | `deezer_last`, `enrichment_last`; `direct` green |
| C10 the route's probe the ordinary one alone | artist-image returned 404 no_image, want 202 pending |
| C11 the manual-reset test's reset removed | 0 row(s) wait after Retry missing, want both artists' 3 |

C5's first run read green on the tagged track: its white-space fingerprint name was vetoed by the
local-artist check before any lookup, so it fell to the untagged one ("the blank fingerprint name
was recorded"). 88ed4f5f gives the tagged track an empty name, which the veto passes; C5 then
failed as listed.

### Runs

Linux amd64, go1.27.3, the tags `ts_omit_webclient,ts_omit_debugeventbus`, TMPDIR on disk. At 513a72d4, non-race: `./internal/enrich/` ok 23.4 s, `./internal/manifest/` ok 210.9 s,
`./internal/api/` ok 49.2 s; cmd/bridge's four source guards, the rerun list
(`TestARewriteKeepsTheEnrichmentBases`, `TestAConsoleSaveKeepsTheFilesOwnValueForEachVariable`,
`TestTheSettingsPageSaysASaveKeepsTheFilesOwnValueForAVariable`, `TestNoProductionPathAsksITunes`,
`TestAPIEnrichmentRetry`, `TestRetryWhileOffResetsNothing`, the four rollback checks of the
ladder's last step) and `TestTheLadderSchemaIsTheLadders` ok. The race runs, the package gates and
the Windows compile ran on this record's own commit; their results are in the PR.

### Retries after a failed lookup

e6e9af36 holds the tests beside two seams, red on 460665bf's behaviour: `OpenStoreWithClockForTest`,
names-only there (the clock is ignored, so the open's cleanup still reads the wall clock), and
`Enricher.TurnForTest`, one of Run's turns. 63194fc6 holds the fix and this section; 7ea547e6 and
e0bedc03 strengthen two tests where a control showed a gap (below); the commit after them records
the controls.

What changed, and why:

- An answer the Deezer client could not take whole is `errDeezerIncomplete`: a search or picture
  body cut short of its declared length (read whole within its cap, the read's error kept), or a
  search body that is no object holding a `data` array (absent or `null`), or one carrying an
  `error` envelope beside data a picture could have been taken from. It backs the name off like a
  transient failure and never ends it. `IsTransient` is unchanged, so MusicBrainz's and the covers'
  classification is untouched, and the switch's check at the client's return stays where it was.
  A complete answer still ends a name: no match, a 404 or an empty picture at once, a body that is
  no image or a refused host at the fifth failure in a row.
- A failure of this host's cache is charged only while the lookup's context is live, both switches
  are on, the key is not blank and the pair's account is due, a missing account being due; five
  siblings failing at one instant charged five failures, Deezer off or on. The MBID path counts as
  a portrait only when it is a regular file: a directory there was taken for one and settled the
  rows' claims.
- An ended name stays in its row's claim (`DeferPortrait` for a settled outcome as for a kept one;
  `SettlePortrait` and the claim's settled keys are gone), and `DeferredPortraitPage` leaves out a
  name whose account has ended as it leaves out one waiting. The decision: a name's end is its
  account's, never its claim's. It is what keeps an untagged track's query runnable once the retry
  has dropped its fingerprint verdict (the retry's `Forget("")` drops matches as well as misses),
  and what lets a stamp that read the ended name before the reset keep it: with the name dropped
  from the claim, both lost the retry.
- Retry missing's artist-image facet is the operator's override (the decision of 2026-12-06):
  `ResetEnrichedByArtistMBIDs` deletes the selected artists' ended accounts and queues their rows
  in one transaction, whatever `enriched_at` says (the first facet may have queued a row already),
  counting the rows it queued as before and keeping a name's live backoff. The selection is the
  existing one, the distinct artist MBIDs with no portrait cached, folder-scoped for the folder
  retry, skipped with Deezer off. A changed file's rescan, a fresh sibling and a restart keep
  reusing the verdict, and different names keep separate accounts.
- A caller with a store reads and writes no negative cache, since the reset can undo the account
  it would shadow; with none, the cache keeps the artist and the name's key.
- The store's clock reaches the open's cleanup: `OpenStoreWithClockForTest` hands it to `openStore`,
  `OpenStoreAdmitted`'s body, before the ladder runs, and production keeps `time.Now`. The
  open-lock sweep's tables name `openStore` as the admission body. An account no claim names is
  pruned at an open alone, past thirty days by that clock.
- A page counts as progress only where an artist's portrait is held: an ended name no longer
  changes its claim, so a page whose names all end leaves the next page to the poll's pause, which
  keeps a store that cannot record an account from asking Deezer again at once.

A switch turned on mid-turn can be said a turn late. Run notes the switches for its line
(`switchReport.note`) at the start of each iteration, while `turn` asks Deezer's switch after its
batch, so a switch turned on during the batch runs the kept lookups in that turn and its line comes
at the next iteration, a poll later at most.

#### Prerequisite reds

Each leaf alone, `-count=1`, the tags, at e6e9af36, every prediction written before the run. These
reds show that each test reaches the behaviour the fix changes, on the base's code; they are not
evidence that a test catches the fix's removal, which the controls below are.

| Leaf | First failure |
|---|---|
| `TestPortraitIncompleteAnswer/error` | 1 picture request(s) after searching ["Name A" ×5], want 0 |
| `TestPortraitIncompleteAnswer/{missing,null,short_search}` | the name ended true at 4 failure(s) (err <nil>), want false |
| `TestPortraitIncompleteAnswer/short_image` | the name ended true at 5 failure(s) (err <nil>), want false |
| `TestPortraitRepairBudget/{off,on}/canonical` | five siblings' lookups charged {Failures:5 NextAt:00:16:00}, want none off and {Failures:1 NextAt:00:01:00} on |
| `TestPortraitRepairBudget/{off,on}/mbid` | S/1.flac waits by [], want Name A |
| `TestPortraitOperatorRetry/{miss,exhausted}` | restart false: explicit retry made zero new searches |
| `TestPortraitOperatorRetry/barrier` | a stamp that read the ended name before the reset: searched ["Sibling"], portrait false |
| `TestRetryMissingReopensAnEndedPortrait` | library-wide and scoped, Deezer on: the selected ended name {Terminal:true} |
| `TestPortraitRetentionOnOpen` | reopened 1m0s later: recent terminal account pruned |

Green there, as predicted: `TestPortraitMixedFailures` (one failure count is the base's own, which
the test pins through the route), `TestPortraitRefusalEvidence` (a test of the check itself), the
four complete answers that end a name (`clean_miss`, `not_found`, `empty_image`, `invalid_image`),
and the adapted tests: the sibling-cap and miss cases on a changed file's rescan, the cancel case
restructured, and the four probes that asked the negative cache by the artist alone, which could
not be true once it was keyed by the artist and the name.

#### Mutation evidence

From committed green (R1 to R9 at 7ea547e6, R7 again and R10 on at e0bedc03), each an exact-once
edit restored from memory, each target run alone with `-count=1` under a 90 s timeout,
`git status` clean after each, every prediction written before its run. Each went red as
predicted, R7 after the repeat below.

| Control | Red |
|---|---|
| R1 an incomplete answer counted toward the end | `TestPortraitIncompleteAnswer/{error,missing,null,short_search,short_image}`: ended at 5 |
| R2a the error envelope taken | `/error` alone: 1 picture request |
| R2b a cut search body taken | `/short_search` alone: ended at 4 |
| R2c an absent or null data array taken | `/missing`, `/null`: ended at 4 |
| R3 a cut picture counted toward the end | `/short_image` alone: ended at 5 |
| R4 any entry at the MBID path held | `TestPortraitRepairBudget/{off,on}/mbid`: S/1.flac waits by [] |
| R5 the local charge ungated | all four leaves: charged 5 |
| R5a, R5b the due check, the Deezer check, alone | the `on` leaves (5), the `off` leaves (1), each pair alone |
| R6 the reset deletes nothing | `TestPortraitOperatorRetry/{miss,exhausted}`: explicit retry made zero new searches; `/barrier`; `TestRetryMissingReopensAnEndedPortrait`, both scopes |
| R6b the reset takes live backoffs | `miss`, `exhausted` and the admin test: the live backoff gone |
| R6c the reset reaches every artist | `miss`, `exhausted` and the admin test: another artist's ended name gone |
| R7 an ended name dropped from its claim | `miss`, `exhausted`, `barrier`: the retry searched ["Sibling"] |
| R8 the page reads ended names | `TestDeferredPortraitOutcomes/fairness`: later artist starved |
| R9 a store-backed caller keeps the negative cache | `miss`, `exhausted` (warm): explicit retry made zero new searches; `barrier` |
| R10 the open's cleanup on the wall clock | `TestPortraitRetentionOnOpen`: recent terminal account pruned |
| R10b the boundary inclusive | an account exactly thirty days old pruned |
| R11 the sixth attempt suppressed | `TestPortraitMixedFailures`: the sixth lookup of five 503s, after a restart, 404; the incomplete leaves at their sixth |
| R12 one name's count read for the artist | the two-name artist 404 while its other name has none |
| R12b five failures still pending | five 503s alone answered 202 with Retry-After |
| R13 a refusal recorded in the account | the four replaced probes and `TestDeezerOffAsksDeezerNothingAndStillFetchesCovers` |
| R14, R15 one arm of `refusedPortrait` each | `TestPortraitRefusalEvidence/negative_entry`, `/durable_account`, each alone |
| R16 the text path records nothing | `TestDeferredPortraitOutcomes/cached`: before the portrait is there, A/1.flac waits by [] |
| R17, R17b the facet ungated, each scope | the admin test's Deezer-off leg of that scope |
| R18, R19 the canonical link after the switch, after the backoff | `/off/canonical`, `/on/canonical`: the portrait once there |

R7 was predicted red in all three leaves and left `exhausted` green on its first run: there the
untagged row's name ends during a page turn, and no stamp of that row followed, so nothing wrote
its claim again. e0bedc03 changes that row's file after its name ends, as a rescan may, and R7
then failed all three.

R8 had no test before 7ea547e6: an ended name settles from its account with no request, so a page
that read it every turn asked Deezer nothing more and only held its page; the fairness case now
puts an ended artist between a waiting one and the later one.

#### The cancel case's test controls

Each under a 90 s outer timeout, `-count=1`. On the case as restructured: a forced exit before the
request (T1) failed in 1.3 s, one once the lookup is held at Deezer (T1b) in 1.2 s, each naming
itself, its cleanup having cancelled, let go and joined the turn; a turn that does not end once
cancelled (T2, the goroutine held after it) failed in 31.2 s, "the cancelled turn did not end while
Deezer held its lookup", and its cleanup then let go and joined it. On the case as it was (an
archive of 460665bf, the same edits): T1 failed in 2.9 s with the turn never joined, left running
over a store its cleanup closed; T1b's cleanup waited 11.1 s on the fake Deezer's close, until the
client's own 10 s timeout let the held request go, the turn again left running; T2 stalled at its
`<-done` until the 90 s timeout's panic.

### Search answers at the cap

158c82ae holds the regressions of this section and the two after it, over 64852264's code; the
commit after it holds this fix.

`SearchArtist` read its body through `limitJSONBody`, which stops at the 8 MiB cap without saying
whether the body went on. A search body of `{"data":[]}` and spaces one byte past the cap, or one
whose header declared a byte more than the cap it delivered, parsed as a complete no-match and
ended the name at once. The read now goes to the cap and a byte (`io.LimitReader` at
`maxJSONResponseBytes + 1`, the constant `transport.go` already holds): a body past the cap is
refused before it is parsed, and with a read error it is `errDeezerIncomplete`'s return, so it
backs the name off and never ends it. A body that fills the cap exactly is still an answer. The
switch's check at the return, MusicBrainz's and iTunes' decoders and the drains are unchanged.

`TestPortraitIncompleteAnswer` gained three bodies: `exact_cap` (8 MiB declared and sent: one
search, no picture, the name ended at once), `over_cap` (a byte more sent with no length declared,
chunked) and `short_at_cap` (a byte more declared, the cap delivered, the connection closed); and
every row's Deezer bodies record a read asked of them once they have given the cap and a byte
(a `LimitedReader` whose end hands on to a reader that marks the read, so a last read that
carries its EOF beside its data is not taken for one past it).

Reds at 158c82ae, each leaf alone, `-count=1`, predicted before the run: `over_cap` and
`short_at_cap`, "the name ended true at 4 failure(s) (err <nil>), want false"; `exact_cap` green,
as predicted, and so were the nine rows before them.

### A portrait that is no regular file

The commit after the cap's holds this fix. The enricher held its MBID path to a regular file
already, but linked the canonical file whatever it was: a named pipe at the canonical path, which
the filesystem hard-links as it would a file, became the MBID path's entry and settled the row's
claim. The canonical file is now held to a regular file before `linkOrCopy` too (whose copy, where a
link is refused, would read the pipe and wait for a writer), refused as this host's cache
(`errPortraitLocal`), wrapping `fsutil.NotAFileError` with the kind `fsutil.NotAFile` names.

`/v1/artist-image` answered a directory or a socket at the portrait's path `500 internal`:
`fsutil.OpenAsFile` refuses a directory with a typed error the route did not read, and a socket
fails its open untyped (ENXIO on Linux). The route now serves a regular file alone, checked before
the open and on the opened file (a Windows reparse point that names nothing opens as a file there),
closing a handle it refuses; an entry of another kind, or an open its kind refused
(`fsutil.NotAFileKind`), goes through the miss classifier as an absent file does. Any other fault
stays `500 internal`: a link to itself (ELOOP) is the test's guard against a classifier that takes
every error for a miss. The rule is the portrait route's alone; the other byte routes keep their
refusals.

`TestPortraitCanonicalFIFO` (Unix) binds a row while Deezer is off, plants the pipe, checks that
this filesystem hard-links it, seeds four failures with the name due and turns once with both
switches on, bounded by `fsutiltest.AwaitPastFIFOs`. `TestArtistImageWhilePortraitDeferred` puts
each entry at the portrait's path at each of the five account states and compares its answer with
no file's: a directory everywhere, a socket and a link to itself on a Unix host
(`files_not_a_file_test.go`), the link's stat required to be ELOOP and its answer `500 internal`.

Reds at 158c82ae, predicted before the run: `TestPortraitCanonicalFIFO`, "waits by [] for "",
MBID entry true, {Failures:0 …} (<nil>), 0 request(s)": the claim settled, the pipe linked, the
account forgotten; `TestArtistImageWhilePortraitDeferred`, "failure 1, a directory at the
portrait's path (<nil>, stat <nil>): 500 internal; want … 202 pending as for none", the same for
the socket, and at five "… 404 no_image as for none"; the link to itself green there, as predicted.

### The cancel case's client timeout

The cancel case held its search at the fake Deezer under the client's own 10 s timeout, inside a
30 s bound, so a cancel that never reached the search still ended the turn, through the timeout,
and the case passed. 158c82ae sets the case's client timeout to zero before the turn starts; the
rest of the case is as it was. Its control below shows the difference.

#### Controls

From committed green (c4d3d8d7), each an exact-once edit restored from memory, each target run
alone with `-count=1` under a 90 s timeout, `git status` clean after each, every prediction written
before its run. Each went red as predicted.

| Control | Red |
|---|---|
| C1a the cap's equality refused (`>=`) | `TestPortraitIncompleteAnswer/exact_cap` alone: the name ended false at 1 failure(s) |
| C1b a body past the cap taken | `/over_cap` alone: the name ended true at 4 failure(s) |
| C1c the short read's error dropped | `/short_at_cap` and `/short_search`: the name ended true at 4 failure(s) |
| C1d the read unbounded (the overflow check kept) | `/over_cap` alone: a body was read past 8388609 bytes |
| C2a the canonical refusal not this host's cache | `TestPortraitCanonicalFIFO`: {Failures:5 … Terminal:true}, the claim kept, nothing linked |
| C2b every error taken for a miss | `TestArtistImageWhilePortraitDeferred`: a link to itself, ELOOP, 202 pending at each state |
| C2c no check before the open | the same test: a socket at each state 500 internal; the directory green (its typed refusal) |
| C5 the search's request without the caller's cancel (`context.WithoutCancel`) | on 64852264's case: passed in 10.12 s, through the client's timeout; on the case as corrected: failed in 30.12 s, "the cancelled turn did not end while Deezer held its lookup", its cleanup then let go and joined the turn (the run 31.2 s, no timeout panic) |

Restored, each leaf alone: the cap rows, the pipe, the route and the cancel case green, the cancel
case in 0.6 s. No test on this host reaches two of the route's branches: an open its kind refused
after a stat that found a regular file (the entry changed between the two), and an opened file that
is not regular (a Windows reparse point that names nothing).
