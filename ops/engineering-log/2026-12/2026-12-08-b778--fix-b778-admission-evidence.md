## 2026-12-08 — B778: an admission takes the rung published beside its set

Branch `fix/b778-admission-evidence`, from main `d5356d22`; commits `b86c997a` (the tests), `939b84af` (the fix),
`6e88f212` (the paragraph under the admission entry in `ops/History-rules-player.md`) and this record's.

The defect: a refresh that moves only evidence keeps the set's pointer and publishes the new rung in the pair's view
alone (`publishLocked`). `admitDSD` and `readmitDSDLocked` copied the set's own, older `Plan.Evidence`, and where the
step came while an occurrence opened, the readmission found the same pointer at the open's end and returned at once,
though that end is where the admission settles. The observation published the older rung, and the wire fell back to
it once a later generation replaced the set.

The fix: `publishedRung` takes a native or DoP plan's rung and date from the pair published, at the tuple's place
among the set's native and DoP plans, only where that pair is the set's own. `admitDSD` calls it before it keeps the
plan; `readmitDSDLocked` after `selectFor`, and at the same pointer, where the occurrence keeps its plan and takes the
rung alone. The readmission loads the pair before the set, since a publication stores the set first: no seam stands
between the two loads, so no test pins that order, and the source holds it.

Red first, as predicted in writing: at `b86c997a` `TestAnEntryAdmittedAfterAnEvidenceStepCarriesThePublishedRung`'s
four subtests and `TestADoPAdmissionAfterAnEvidenceStepCarriesThePublishedRung` failed, each carrying `{Rung: On:}`
for `{Rung:streaming_observed On:2026-11-06}`; `TestAnAdmissionBesideAnotherSetsPairKeepsItsSetsRung` passed.

Controls, from `939b84af`, each predicted in writing, restored and the tree clean after, all as predicted: the fix
reverted (the same reds); the same-pointer call removed (`opening` alone); the readmission's call after `selectFor`
(`readmitted` alone); the admission's (`leading` and the DoP case); the guard's set comparison (the guard case alone,
the older pair's rung under the new set's plan); the place fixed at 0, counted over every plan, or DoP dropped (the
DoP case alone, each).

Runs: Linux amd64, Go 1.27.3, the tags `ts_omit_webclient,ts_omit_debugeventbus`, TMPDIR on disk. On `939b84af` the
eight tests of the targeted `-race` run passed, and `internal/player/playback` and `internal/alsapcm` under `-race`,
`internal/api` and cmd/bridge's player tests. The gate's results, on this commit, are the PR's.
