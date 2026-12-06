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
