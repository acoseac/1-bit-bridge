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
`Enricher.TurnForTest`, one of Run's turns. The commit after it holds the fix and this section, the
one after that the controls' results.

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
