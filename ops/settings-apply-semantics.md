# Settings apply semantics

Which `PATCH /api/settings` fields take effect immediately, which need a
supervised restart, and — for the hosted product — which ones a control plane
must schedule a bounce for.

**Audience:** the cloud control plane, and anyone changing how a config field is
consumed. **Scope:** the admin surface only. Nothing here is on `/v1`;
`ProtocolVersion` is untouched by all of it.

Kept in `ops/`, not `docs/`, per the repo rule — `docs/` is a public website. This
file names no hosts, no keys and no unfixed weaknesses, so the placement is
convention rather than necessity.

---

## The response

```json
{
  "restartRequired": true,
  "fields": {
    "libraryName":         { "status": "live" },
    "libraryWatchEnabled": { "status": "restart" },
    "backupKeep":          { "status": "unchanged" },
    "autoOptimizeEnabled": { "status": "restart",
                             "reason": "no auto-optimize sweeper is wired on this bridge …" }
  }
}
```

`fields` carries an entry for every field the request **supplied**, including
ones that turned out to be unchanged. Absence means "you did not send it", which
is a different fact from `unchanged` ("you sent it and it was already that").

| status | meaning | control-plane action |
|---|---|---|
| `live` | in effect now | none |
| `restart` | persisted to `bridge.yaml`; the consumer captured the old value at boot | schedule a supervised restart |
| `unchanged` | supplied at its current value; nothing was written | none |

`restartRequired` is the legacy blanket boolean, **derived** from the map
(`applyReport.needsRestart`) rather than tracked beside it, and carried
indefinitely — the bridge is open-source and self-hosted, so the set of scripts
reading that key is unknowable. Deriving it is what stops the two drifting;
`TestRestartRequiredIsDerivedFromTheFieldReport` pins it in both directions.

### `reason`

Populated **exactly when the outcome depended on this bridge's runtime state**
rather than on a static property of the field. Two shapes qualify:

**The status could have been different elsewhere.**

- `autoOptimizeEnabled` → `restart` because no sweeper is wired here.
- `mdnsEnabled` → `restart` because no mDNS lifecycle is wired.
- `tailscaleMode` → `restart`, naming which transition it was. A change to
  `disabled` is `live` or `restart` by what this process runs, and a `restart`
  says why.

**The status is `live` and the change applied, but the feature is inert for a
reason the operator can act on.**

- `fingerprintEnabled` → `live`, "saved, but fpcalc is not installed on this
  bridge, so no fingerprinting will run". A restart would change nothing, so
  `restart` would be a lie — and silence would have the operator move the switch,
  read "Saved.", and never learn that nothing will happen.
- `upscaleEnabled`, `analysisEnabled`, `optimizeEnabled` and
  `autoOptimizeEnabled` switched on → `live`, "saved, but sox is not installed
  on this bridge, so nothing will be generated" (or the no-FLAC form) when the
  sox gate says no. The last two carry it since 2026-09-28, when the CarPlay
  kind and its pre-generation began reading that gate.

**What does not qualify:** `listenAddress` → `restart` because listeners bind
once. True on every bridge, and spelling it out for all the restart-bound fields
would be twenty near-identical strings the reader learns to skip — at which point
the ones that carry information get skipped along with them.

### Why the value is an object

`{"scanIntervalSec": "restart"}` is shorter and one breaking change away from
being wrong. The honesty rule below **is** a reason-generating rule, so the shape
that needs `reason` is the shape we already have. Adding a key to an object is
additive; widening a string into an object is not.

---

## A setting a variable sets

`Load` applies a `BRIDGE_*` variable over the file, and `GET /api/settings`
shows the value it set. Every console save (this PATCH, the variants folder,
the roots, the player's writes, the UPnP servers) goes through
`CfgHolder.UpdateChecked`, which writes, for each leaf a variable set at the
start that the save left at that value (compared by value: an empty list is
none), the file's own value, read from the bytes the save's turn of the
file's lock found, by `Load`'s own decode, and no key where that is the
leaf's zero value, what a file that writes none gives, whatever the field's
tag; so the variable never lands in the file, nor a key the file did not
write, and a start without it reads what the file said
(`config.filedEnvValues`, `Config.marshal`, backlog B761). A save that
changes such a leaf writes and runs the change, `live` or `restart` as its
row says, and the variable sets the leaf again at the next start: the
Settings page says so. The two enrichment switches and the update check's
keep their own rule (`config.filedSwitches`, B617 and B761): a change to on
writes no key.

---

## Two rules that keep the report honest

### 1. Never split a field's halves

Either **every** consumer of a config field reads it live, or **every** consumer
takes it at boot. Never one of each.

The failure this prevents: hot-applying a cheap struct field (so `/v1/health`
starts advertising the capability) while reporting `restart` (so the settings
response calls the same change pending). The two surfaces contradict each other
in the same breath, and a `partial` status would only name the contradiction
rather than remove it.

Applied:

- `optimizeEnabled` → fully live, by making the auto-optimize sweeper
  unconditional (the same move fingerprint makes).
- `atlasEnabled` → fully boot-bound, staying alongside its file-backed harvest
  state store.

With the rule applied there is no remaining field a fourth status would describe.

### 2. When a change cannot take effect, say so

The rule the auto-optimize toggle established. A field that hot-applies *when the
subsystem is wired* must still answer `restart` on a bridge where it is not —
with a reason. Reporting a silent success there has the operator flip the switch,
watch nothing happen, and have nothing to act on.

This is why the answer is computed **inside** the `CfgHolder.Update` closure, at
the same sites that used to set `restart = true`, and never derived afterwards
from a static field → semantics table: a table computed outside the closure
cannot see this bridge's wiring.

---

## The matrix

Classes describe *how the value is consumed*, not how important it is.

- **A — hot.** Read from the live holder per use, or backed by a real start/stop
  lifecycle.
- **B — convertible.** A captured scalar or a static ticker where a closure over
  the holder would do.
- **C — lifecycle.** Needs runtime start/stop of a boot-wired subsystem.
  Emptied by the always-construct-never-stop move — see below.
- **D — permanent.** Restart-bound for a reason that will not change.

| Field | Class | Status today | Notes |
|---|---|---|---|
| `libraryName` | A | `live` | Read per request by `/v1/health`, admin pages, pair URL. The mDNS *instance name* only re-reads on the next `Set(true)`, so a rename does not re-advertise Bonjour until mDNS is toggled. Stored trimmed (`config.TrimLibraryName`, the app's pairing-parser trim). A name that is blank once trimmed is **refused**, 400 `validate`, and nothing is written: stored, it was served as `""` live and as `DefaultLibraryName` after a restart, which is what Load serves a config without one (rule 1 above, broken by one field). A name over `config.MaxLibraryNameLength` (256 runes) once trimmed is **refused** the same way (`config.CheckLibraryName`): the app refuses a pairing code whose name is over 256 Characters, and until 2026-09-27 such a name went `live` and the next QR did not pair. A config or `BRIDGE_LIBRARY_NAME` holding one, or one that is not UTF-8, is served repaired (`config.RepairLibraryName`) with a warning, never refused at load. |
| `customEndpoints` | A | `live` | Read per request by `advertise.Endpoints()` and `/v1/health`. `customEndpointsText` is the textarea form of the same field and reports under this key — the array form wins when both are sent. Cert SAN coverage for a new host stays operator-driven. |
| `duplicatesFilter` | A | `live` | Closure over the holder, read per stamping pass; the PATCH nudges `TriggerDuplicatesPass`. |
| `autoOptimizeEnabled` | A | `live` (+reason when sox is unusable) / `restart`+reason | Shared `enabledFn` read per sweep; nudged in both directions. `restart` with a reason when no sweeper is wired. The sweeper's gate is the CarPlay kind's live gate (the upscale gate, sox included) AND this flag; until 2026-09-28 it read the three switches alone, so on a bridge without sox every sweep queued jobs that failed and struck their files. |
| `mdnsEnabled` | A | `live` / `restart`+reason | `mdnsLifecycle.Set(bool)` — a real start/stop. `restart` with a reason when no lifecycle is wired. |
| `tailscaleMode` | A / C | `live` / `restart`+reason | A change into `cli` or `tsnet` is `restart`: it rewires the auto-pilot and the listener composition, and the reason names which transition it was. A change to `disabled` is answered from what this process runs (`admin.Deps.TailscaleRunning`), never from the mode saved last, since serve builds one of the two backends at startup and a save moves neither (backlog B1839). It is `live` where the `cli` auto-pilot runs, which `TailscaleDisable` stops once the change is saved and published, and where neither runs. It is `restart` where the built-in node was built, whether it runs, starts or failed to: nothing stops it before the process ends, and the reason says that the bridge may stay reachable through it until then. It is `restart` with other words where nothing says what runs, or nothing is there to stop the auto-pilot with, which is a wiring fault. While an off waits for the built-in node, the status carries `disablePending` and the tile says "Off after a restart", on a public bridge too, where the tile is hidden otherwise. Until 2026-12-28 the mode saved last decided: on a bridge that ran the built-in node, `cli` and then `disabled` answered `live` while the node went on. |
| `tailscaleUploadDiagnosticLogs` | D | `restart` | `tailscale.uploadDiagnosticLogs`, the operator's consent to the embedded node uploading Tailscale's diagnostic logs (backlog B749); off unless true. Serve applies it to its process (`TS_NO_LOGS_NO_SUPPORT`) as it builds the node at startup, and upstream chooses the node's log transport as the node starts, so a change waits for a process restart in every mode, and does nothing outside `tsnet` mode. Once a node has run with it off, the process keeps the variable set until it exits, so turning it on applies at the bridge's next launch: quit the bridge, its menu included, and launch it again, or restart its service; the menu's Start now, and the start `bridge init` offers, run serve in their own process. So does a stop that gave up on a node whose start, the setting on, had stalled: no new upload starts after it (backlog B830). A tailnet that requires the logs refuses a node without them, and the Tailscale tile says what to change, and, where the setting is on and the uploads are off all the same, what holds them off. |
| `listenAddress` | D | `restart` | The `/v1` listener bind. While `output.player.openhome` is on, an address on the OpenHome surface's port is refused, 409 `openhome-port-clash`, nothing written: the next start would turn the player off over it (B612). |
| `adminAddress` | D | `restart` | The admin listener bind, and the loopback-only enforcement point. Refused on the OpenHome surface's port as `listenAddress` is. |
| `scanIntervalSec` | **A** | `live` | `RunPeriodic` and the analysis sweeper both re-read a provider before each wait; the cadence rearm wakes them so the new value binds now. |
| `backupIntervalHours` | **A** | `live` | Provider re-read before the startup snapshot and before each wait. The ticker goroutine is now started **unconditionally** and parks when the interval is 0, which is what makes `0 → N` observable; at 0 from boot it parks before its startup snapshot too, so it writes and prunes nothing. Until 2026-10-02 the shared loop swept before it read the interval, so `intervalHours: 0` took a snapshot and pruned at every boot (backlog B209). `TestServeWithBackupsOffTakesNoSnapshotAndFollowsItsCadenceLive` checks the loop itself, not the report: armed after `0 → N`, parked after `N → 0`, no snapshot. |
| `backupKeep` | **A** | `live` | Read at prune time, which is the only moment retention means anything. No rearm — there is no parked wait to disturb. |
| `retentionPlaybackHistoryDays` | **A** | `live` | The daily sweeper reads `cfg` through the holder at the top of every pass, so the next tick sees the change. No rearm: the interval is a compile-time const, not a config field, so there is no parked wait to disturb — the same shape as `backupKeep` above. Validation refuses 1–89 (the bounded smart-mix windows run to 90 days) and anything above `MaxRetentionDays` (past ~349 years the cutoff timestamp overflows and the reap deletes the whole table). |
| `retentionDeviceRegistrationDays` | **A** | `live` | Same loop, same pass. Orphaned registrations — rows bound to a revoked token — are reaped regardless of this setting; this is the policy half only. |
| `updateAutoInstall` | **A** | `live` | Read at the top of every poll cycle. Symmetric in both directions — see the note below. |
| `updateQuietHours` | **A** | `live` | Resolved at the auto-install gate, not at construction. |
| `updateCheckIntervalHours` | **A** | `live` | The poll loop re-reads the cadence before each wait (rearm-woken), clamped by the same floor/default `New()` applies. |
| `updateCheckEnabled` | **A** | `live` | `update.checkEnabled` (backlog B761). The updater asks the live holder at every check's admission (the start's, a tick's, Check now's), at every install's start and again at its decision under the install marker's lock, before the auto-installer begins one, and for every status (`updater.Options.CheckEnabled`); the PATCH tells it once the change is saved and published, never after a save that failed (`Deps.UpdateChecksSwitched`, `Updater.ChecksSwitched`, not the cadence rearm, which restarts every loop's wait). Off stops every check under way and every install not yet past that decision, each through its own context; refuses Check now and Install, 409 `update-checks-off`; asks GitHub nothing at a tick, which fires only a restart the auto-installer deferred after a swap that committed; and shows no cached update, in the console's status, the Jobs card and `/v1/health`. The console's Roll back, a start's rollbacks, the status and the install's probation are never refused for it. On rearms the cadence, a full interval from the save, asking nothing and installing nothing, and a tick armed before the change, or while the switch was off, asks nothing either (the poll loop's schedule, taken at arming against `switchGen`, which every `ChecksSwitched` advances under `gateMu`; B761's round 2). Only off is written: on clears the key. An off is decided and saved under the install marker's lock, taken before the console's lock and the holder's and let go once the updater is told (`Deps.UpdateChecksOffSave`: `updater.LockForChecksOff`, then `updater.ChecksOffRefused`; B761's round 3), so it lands before an install's decision or after its swap: a holder past the lock's wait, or a lock that fails, is 409 `marker-locked`; a wait the request's end stops, serve's stop among them, is 503 `stopping`, in words that claim no cause; while an install on probation would roll back to a backup that refuses the key, the off is 409 `update-checks-off-refused`, or `update-checks-off-unchecked` where the backup does not answer; an install marker that cannot be read is 409 `update-checks-off-unchecked` too, in words of its own, while a backup stands beside the binary or cannot be looked up, and saved where none stands there (B761's rounds 4 and 5: one that is not there or does not parse is no install, as at a start); and an off whose switch another save turned on after its look is 409 `update-checks-changed`. On the bridge's Windows service an off whose wait finds the lock held by another process's install of another version, which serve's own updater did not arm, is refused at once, 409 `marker-locked` in words of its own, since that install's swap stops the service (`updater.ChecksOffWait`, `Updater.Armed`; backlog B831). Each refusal saves nothing, publishes nothing and tells the updater nothing. `BRIDGE_UPDATE_CHECK_ENABLED` sets it at every start, read as the key is (a value that reads as neither is off); a console save writes the switch only when it changes it, and the file's own value otherwise (`config.filedSwitches`). The PATCH is the one live path: a hand edit of the key, or a change of the variable, reaches the running service at its next start. `bridge update` reads the file and its own environment as it starts, and again from the same file as its install begins and at its decision (`updater.InstallOptions.RereadSwitch`), refusing on settings that no longer load. Owned by the `updates` managed control. |
| `upscaleEnabled` | **A** | `live` (+reason when sox is unusable) | Pool constructed unconditionally and never stopped before shutdown; one shared live predicate (the flag AND a usable sox) gates the health flag, the manifest variant gate, every enqueue path, the console's batch submit and size projection (`admin.Deps.UpscaleActive`), the console's tile and `/v1/upscale/stats` (`enabled`), through the CarPlay kind's gate, the auto-optimize sweeper, and the pool's take of every queued job, so a switch-off drops the queue rather than rendering it (backlog B155; a job already rendering finishes). The sox probe is lazy + TTL-cached. Until 2026-09-28 the projection was the one consumer still taken at boot: its two helpers were wired only when the flag was on at startup, so it answered 503 after the flag went on and projected after it went off, until a restart, while this row said `live`. The tile, `/v1/upscale/stats` and the sweeper were live and read the flag without the sox half, so a bridge without sox reported the feature on there while health said off. |
| `uploadEnabled` | **A** | `live` (+reason when the subsystem is absent) | The upload manager is constructed unconditionally at boot; the handlers read `cfg.Upload.Enabled` from the runtime holder per request, so a flip binds on the next call with nothing to nudge and no parked wait to disturb. `restart` with a reason only when `Deps.Upload` is nil, which is a wiring fault rather than a setting — reported so a misconfiguration does not read as the operator's own choice. Deleting content is a SEPARATE gate: enabling an additive feature must never silently enable a destructive one. |
| `allowDelete` | **A** | `live` (+reason when the subsystem is absent) | The trash manager reads the gate LIVE on every mutating call, so a flip binds on the next one. Its own gate, deliberately never folded into `uploadEnabled`: enabling an additive feature must not silently enable a destructive one. A nil gate fails CLOSED — the safe direction for the only thing in the bridge that removes library content. |
| `analysisEnabled` | **A** | `live` (+reason when sox is unusable) | Same shape as upscale: pool and sweeper constructed unconditionally, one live predicate (the flag AND a usable sox, `analysisActiveFn`) gating the health flags, the sweeper's passes, the pool's take of every queued job (a switch-off drops the queue, backlog B155; the job already running finishes) and the console's analysis stats, whose `pool` counters are left out while the gate is closed, as the upscale tile's are. Until 2026-09-29 that `pool` was served whatever the gate said, so the Jobs card showed a queue line beside its off badge (backlog B113). |
| `smartPlaylistsEnabled` | **A** | `live` | Store wired unconditionally; the health flag and the endpoint both key off one `smartPlaylistsActive()`. The regenerator is started unconditionally and gated per run. The console's Smart mixes page reads it per request from `GET /api/player/mixes` (`enabled`); until 2026-09-28 it read the page seed, once per page load, so a save in that page's own gear left it saying "off" until a reload. |
| `optimizeEnabled` | **A** | `live` (+reason when sox is unusable) | Health advertisement, the console's optimize kind (batch submit and projection) the pre-generation sweeper and the pool's take of a queued `optimize` job (backlog B155) all read it live, through one closure: the upscale gate AND this flag (`carPlayOptimizeActiveFn`). The sweeper is wired unconditionally, like the pool. |
| `dsdRenderEnabled` | **A** | `live` (+reason when ffmpeg lacks the DSD decoders) | Every DSD gate — the `dsdRender` health flag, the `pcm` kind, the enqueuer, the coordinator walks, the sweeper's candidate query, the admin coverage mirrors and the pool's take of a queued DSD job (backlog B155) — reads one live caps closure (the flag ∧ the cached ffmpeg probe). A flip also nudges the auto-optimize sweeper. A restart would not install ffmpeg, so `live` + reason is the honest answer when the toolchain is missing. |
| `libraryWatchEnabled` | C | `restart` | fsnotify watcher with a `scanWG` / `closing` drain contract guarding a SQLite-corruption vector. |
| `cloudCopyEnabled` | C | `restart` | `cloudCopy.enabled` (backlog B2023): serve starts the sign-in to 1-bit Cloud, with its plan and its copy, or none, once, from the boot snapshot (`startCloudCopy`), and the page `/cloud` says when a change waits for a restart. The Settings page sends the switch only where its box is not as the page was given it or last saved it, so that an old window's save of another setting never turns it on again; where a save that carried it got no answer, the page reads `GET /api/settings` for the box and for what it compares with, and holds the box, which leaves the switch out of every save, until such a read has answered. Off writes no key, since a release from before it does not start with one. For the same reason an on is asked of `Deps.CloudCopyOnSave` first, which decides under the install marker's lock, taken before the console's lock and the holder's, and together with an off of the update checks in the same save: while this version is on trial after its install the on is 409 `cloud-copy-on-trial`, where the install marker cannot be read 409 `cloud-copy-unchecked`, where the lock cannot be held 409 `marker-locked`, a wait that the request's end stops 503 `stopping`, and an on whose switch another save turned off after its look 409 `cloud-copy-changed`. Each refusal saves nothing. Turning it off is never refused, and ends no sign-in: the page says to sign out first. Owned by the `restart` managed control, and serve starts nothing of it on a bridge where that control, or the setting's own name, is managed, whatever the file or `BRIDGE_CLOUD_COPY_ENABLED` says. |
| `enrichEnabled` | **A** | `live` | `enrich.enabled` (backlog B617). The enricher, the fingerprint gate and its sweep, the artwork and artist-image misses and the manifest's `enrichmentProgress` read it per use through serve's two live closures. Off refuses every MusicBrainz, Cover Art Archive, Deezer, AcoustID and Atlas premium-cover request that starts after it (the harvest's covers included), a mirror's included, takes no answer whose headers arrive after it, and cuts one on the wire off within a second (`internal/enrichgate`): what an answer that finished inside that second gives may still be written locally (a cover, a portrait), and nothing further goes out, since the switch is about what goes out; a refusal is no answer and no miss, so nothing is lost once it is on again. What a pass writes asks the switch again at the write. On resumes at the enricher's next poll (15 s). Only off is written: on clears the key, so the file stays one an older binary loads. `BRIDGE_ENRICH_ENABLED` sets it at every start, read as the key is (a value that reads as neither is off), and the console shows what the live config holds; a console save writes the switch only when it changes it, and the file's own value otherwise, so the variable never lands in the file (`config.filedSwitches`; every other variable's leaf is kept the same way, "A setting a variable sets" below). |
| `enrichDeezerEnabled` | **A** | `live` | `enrich.deezerEnabled`: the Deezer portrait lookups alone. Each of the two requests a portrait takes runs on a context of its own that the switch cancels, and Deezer's client asks it at the send and at the answer, so off sends no new request and cuts one under way off within a second, leaving the batch's other requests running. A lookup it refused is kept on its row, and a save that turns it on, enrichment on, wakes the enricher, which makes the kept lookups at once (backlog B761); rows enriched before a bridge kept them need Retry missing, which also reopens a name Deezer's answer or its failures ended. Written as `enrichEnabled` is; `BRIDGE_ENRICH_DEEZER_ENABLED` likewise. |
| `enrichMusicBrainzBaseURL` | **A** | `live` | Read per use, and the politeness pacing **re-derives from the same live value** — see below. |
| `enrichCoverArtBaseURL` | **A** | `live` | As above. |
| `atlasEnabled` | B / C | `restart` | Deliberately whole: an API field *and* a file-backed harvest state store. **Stays boot-bound under rule 1** — converting only the cheap half is the split this rule forbids. |
| `atlasLyricsEnabled` | **A** | `live` (+reason when Atlas/harvest are off) | The sweep's sink is wired unconditionally and the flag is read per tick, through `config.AtlasConfig.LyricsTierActive` — the same predicate `/api/jobs` renders the card from, so the console and the sweeper cannot disagree. They did: the sweeper took the flag at boot, inside the `if` that decided whether to wire the sink, while the console read it live. Invisible while a restart was the only way to change the value, and this row is what would have made it bite. Rides the harvest credential, so a bridge without one saves the flag and stays inert — reported with a reason, never silently. |
| `fingerprintEnabled` | **A** | `live` (+reason when degraded) | Sweeper started unconditionally behind one shared live predicate; the fpcalc probe is lazy + TTL-cached rather than a boot snapshot. Until 2026-09-28 three console surfaces still spoke of a restart (the Jobs card's Enable button and its degraded hint, the tray's hint) and the Settings chip read the switch as running, so it said "active" without fpcalc. |
| `fingerprintApiKey` | **A** | `live` | The AcoustID application key, which names the program (https://acoustid.org/new-application). The AcoustID client reads both keys once per lookup. A blank submit is a documented no-op and reports `unchanged`.<br>`ACOUSTID_API_KEY` still wins when set.<br>A key AcoustID refuses ends the pass at the first refusal and marks no song as unmatched, and the Jobs page says so (backlog B1824). A save starts no pass and clears nothing: the next pass, or **Sweep now**, looks those songs up with the new key. |
| `fingerprintUserKey` | **A** | `live` | The AcoustID user key, which names the person, who copies it, signed in, from https://acoustid.org/api-key (backlog B1972). From 1 January 2027 AcoustID refuses a lookup without one; the bridge itself never requires it, so the save is `live` with or without one and `fingerprintEnabled` gives no reason for a missing one.<br>`ACOUSTID_USER_KEY` wins when set. Everything else is as for `fingerprintApiKey`: the same rules for a blank or an unchanged value, and the same end of a pass whose key is refused, in words that name the user key. |
| `dlnaEnabled` | C | `restart` | HTTP listener + per-interface SSDP advertisers. |

### Endpoints outside the settings PATCH

| Endpoint | Semantics |
|---|---|
| `POST` / `DELETE /api/roots` | Hot — `Scanner.SetRoots` + `Resolver.SetRoots` + a background rescan. The single ↔ multi-root storage-form flip is handled by `WipeFilesystemTracks`. |
| `POST /api/upscale/variants-dir` | Hot — resolved from the live holder per submit and per disk pre-flight. |
| `POST /api/output/player/enabled` | The Player page's switch (B601), `output.player.enabled`. Answers `restart` (saved; serve decides its player from the boot snapshot, so it starts or stops at the next start) or `unchanged` (nothing written). Turning a running player off withholds its output at once: while it plays or holds a pause (read in the write's config turn), the write is refused with 409 `would_interrupt`, nothing saved, unless the body carries the operator's go-ahead (`interrupt: true`); with it, playback stops and the answer says `interrupted: true`. Refused on a public bridge, off Linux, over a player block that does not read, and where `managedSettings` names `playerEnabled`. |
| `POST /api/output/player/dac` | The Player page's DAC choice (B601), `output.player.device`, from a selection token `GET /api/output/player/dacs` handed out, checked against the box in the write's config turn, just before the save. Same answers, and the same go-ahead: a DAC other than the one the running player started with withholds its output at once until the next start, and choosing that one again gives it back. Refused as the switch is, and where `managedSettings` names `playerDevice`. |
| `POST /api/output/player/openhome` | The Player page's OpenHome switch (B612), `output.player.openhome`: whether the next start advertises the player on the LAN for the 1-bit app to cast to. Answers `restart` (saved; serve reads the opt-in from the boot snapshot alone, so the surface starts or stops at the next start, and only with the player) or `unchanged`. It stops nothing and takes no go-ahead. Turning it on asks the surface's port of the config it saves, whatever `enabled` says: a port another listener of the bridge binds is 409 `player_refused`, nothing saved; with the player off it is saved. The running player judges that clash on its boot snapshot (`config.PlayerEnabledAsBooted`), so no saved opt-in or address reaches it before the next start. Refused as the switch is, and where `managedSettings` names `playerOpenHome` or `playerEnabled`, which owns it too. |

### Not reachable through this surface at all

`deployment.mode`, `dataDir`, `tlsCertPath` / `tlsKeyPath`, and the tsnet state
directory are config-file edits only. Autocert has its own handler and is out of
scope here.

---

## Cadence fields: what "live" means, precisely

A schedule that is re-read *eventually* is not the same as one that is re-read
*now*. Reporting `live` for a 6 h scan interval whose loop will not consult the
new value until the old one elapses is technically true and practically
indistinguishable from being ignored.

So the cadence conversion has two halves, and they ship together:

1. **The provider.** Every loop reads a `func() time.Duration` before each wait
   instead of building one `time.NewTicker` up front. A timer per iteration
   rather than a ticker, because a ticker cannot change period.
2. **The rearm.** `Deps.TriggerCadenceRearm` pokes every such loop when a cadence
   field changes, so it re-reads immediately.

The rearm is **not** a work-nudge. A nudge asks a sweeper to do the work now; a
rearm asks it only to re-read its schedule. Collapsing them would turn "I changed
the backup cadence" into "run a backup", which on a large library is a materially
different thing to have asked for. Separate channels, separate fan-out.

It fires **only on an actual change**, because it restarts the wait: firing it on
a same-value save would push the next scheduled run out by a full interval every
time the operator pressed Save on an unrelated field.

**Dormant is a resumable state.** `interval() <= 0` parks a loop instead of
ending it, and the backup ticker is started unconditionally. The old shape
returned outright — so "disabled" was terminal for the process, and setting
`backupIntervalHours` back to 24 had no loop alive to notice. Costs one parked
goroutine on a bridge with backups off.

**A dormant loop parks before its boot pass, too.** The boot pass is the first
pass of the schedule, so a loop whose cadence is 0 when its settle delay ends
takes none, and a nudge from that window is served rather than drained (backlog
B209). The shared loop swept first and read the interval after until 2026-10-02,
and since the conversion above started the backup ticker on every bridge, that
was a snapshot and a prune at every boot of a bridge whose backups were off. A
`0 → N` rearm still only arms the wait, so the first pass after it comes N later
and is a scheduled one, never the startup snapshot (whose skip-if-recent rule
would otherwise apply): the loop tells each pass whether it is the boot pass.
Of the five loops on `runSweepLoop`, only the backup ticker's cadence can be 0:
the analysis and auto-optimize cadences follow `scanIntervalSec` (1 s or more,
by `Validate`), and the fingerprint and smart-mix ones read a 0 as their
default (6 h and 24 h).

### `updateAutoInstall` is symmetric, deliberately

An asymmetry that hot-applied only the OFF direction was considered and rejected:
it is a hidden state machine, and the ON direction cannot surprise anyone.
`maybeAutoInstall` runs **only** from the poll loop — the admin "Check now" path
deliberately does not call it — the cadence floor is 1 h with a 6 h default, and
the install still has to clear the quiet-hours window and the in-flight sessions
gate (re-checked *after* the download, since a stream may have started during
it). There is no path from "operator ticked the box" to "restart within seconds".

The install options and the restart callback are now wired **unconditionally**
rather than only when auto-install was on at boot. They are inert on their own —
`maybeAutoInstall` returns at its first line unless the gate is on — and leaving
them boot-gated is what would have made the toggle a lie: a bridge that started
with auto-install off would flip the switch, hit the "install opts missing"
defensive branch, and never install anything.

---

## Always construct, never stop

The pools looked like class C — "needs runtime start/stop" — and that framing
was wrong in a way that cost two fields their hot-apply for a while.

**The dangerous half of a pool lifecycle is stopping one.** `Stop`'s ordering
against `Enqueue`, the publisher drain, the fire-state-change-under-lock rule:
those are the invariants with a history of live panics. **Constructing** a pool
is cheap and safe, and an idle pool is a handful of goroutines parked on a
channel.

So both pools are now built unconditionally at boot and never stopped before
shutdown. The flag decides whether the feature **does** anything, not whether it
**exists** — the same wired-vs-active split as the feature gates below, applied
to something that merely looked heavier.

Two things fall out:

- **The sox probe had to become lazy + TTL-cached**, because a boot probe is
  itself a boot snapshot: an operator who installs sox and then enables the
  feature should not have to bounce the bridge to be believed. Same shape as the
  fingerprint toolchain probe.
- **The manifest provider needed a live gate too.** Its `upscaleEnabled` atomic
  is written once at startup, so after a PATCH it would keep stripping (or keep
  emitting) variants against a value `/v1/health` had already moved past —
  a client's manifest disagreeing with health about whether the feature is on.
  `SetUpscaleEnabledSource` supersedes the stored boolean; nil restores it, which
  is what every caller that only calls `SetUpscaleEnabled` keeps getting.

When sox is missing or FLAC-less the toggle still reports `live` **with a
reason**: the setting did apply, a restart would not install sox, and the
alternative is an operator watching a switch they just moved do nothing.

---

## Feature gates: wired vs. active

The conversion that made `smartPlaylistsEnabled`, `optimizeEnabled` and
`fingerprintEnabled` hot is one move repeated three times: **split "is this
feature wired on this bridge" from "is it switched on right now."**

Wired is a boot fact — the pool exists, the toolchain is present, the store is
attached — and it genuinely cannot change mid-process. Active is the operator's
toggle, and it can. Folding both into one boot-time nil check is what made these
restart-bound; separating them is what makes the toggle live without touching any
lifecycle.

Concretely:

- The subsystem is wired **unconditionally** (a store attached, a sweeper
  goroutine started), because a component that only exists when the flag was on
  at boot makes the flag restart-bound however live the rest of the path is.
- Every consumer reads **one shared predicate**. Three copies of the same gates
  is how a card comes to claim "active" while every sweep short-circuits — the
  divergence `/v1/upscale/stats` already exists to prevent.
- A disabled pass records **no status**. Reporting one puts a "last run"
  timestamp on the Jobs card for work that never happened, which is worse than
  looking stale: it says the feature is doing something.
- A card sends **no next run** while its gate is closed (`nextSweepWhileOpen`).
  The loop is armed from the interval whatever the gate says, so the recorder
  holds a time for a pass that will stand down, and until 2026-09-29 the
  analysis, fingerprint, CarPlay and smart mixes cards said "off" beside
  "Next sweep: in 5h" (backlog B156): the same claim as a phantom last run,
  about the future.

`fingerprint`'s prerequisite probe is **lazy and TTL-cached**, not a boot
snapshot. `fpcalc -version` is a fork-exec, and charging every bridge for it to
support a feature that is off by default is the wrong trade; the cached probe
runs the first time anything asks. Its failure is logged **once per process** —
it is consulted on every sweep and every card render, so an unconditional line
would be the per-minute spam the SSDP send-suppression exists to prevent.

`atlasEnabled` was deliberately **not** converted. Its cheap half (an API field)
would convert in a line, but its other half opens a file-backed harvest state
store at boot. Converting one and not the other is exactly the split rule 1
forbids, and the whole-field conversion is a lifecycle change this stack does not
take on.

---

## The enrich base URLs: pacing travels with the host

`pacing.go` makes the politeness interval a function of the base URL rather than
a separate knob, deliberately: it is a contract with two specific HOSTS
(musicbrainz.org at 1.1 s, coverartarchive.org at 500 ms), and a self-hosted
mirror is neither. That is why the pacing is derived rather than configured.

Making the base live therefore has to make the interval live **with it**.
`MinInterval()` re-derives from the same live value; a live base with a frozen
interval is the one mistake in this area that reaches a third party — an operator
clears the mirror URL, the client starts calling public MusicBrainz, and it does
so at the self-hosted 150 ms, roughly 6.7 rps against a service that asks
anonymous clients for one.

**The straddle is safe by construction, not by luck.** Base and interval are read
separately, so a change can land between them. The pacing gap is measured since
the last request to the OLD host, so the first request to the NEW one arrives
with no prior traffic to it at all, and every request after it is paced by the
new host's own interval. The worst case is a single request that waited longer or
shorter than the new host requires while that host has seen nothing from us.

Two smaller rules the tests pin: an empty or whitespace-only live value falls back
to the constructed base (a cleared config field must resolve to the public default,
not to a host-less URL), and a nil provider keeps the captured base and its
captured pacing entirely, which is what every caller other than the serve path
wants.

The enricher needed converting too. It captured the interval into an exported
field at construction, so a live client alone would not have been enough — the
sleeps read the enricher's copy. `mbMinInterval()` / `caaMinInterval()` ask the
client when it has a live base and fall back to the field otherwise, so tests and
the CLI that set those fields directly are unaffected.

---

## Restarting without anyone noticing

A supervised restart is ~2 seconds and the control plane owns the process, so
for a restart-bound field the fix is for the control plane to bounce on the
operator's behalf. The blocker was never the restart — it was that the person
whose stream got cut never asked for anything.

`POST /api/restart` therefore waits for in-flight `/v1/read` + `/v1/download` to
finish first, and **reports whether it managed it**:

```json
{ "restarting": true, "drained": true, "inflight": 0, "waitedMs": 412 }
```

- **Draining is the default**, including for a bodyless POST — a caller that did
  not think about it gets the safer behaviour. `{"drain": false}` opts out.
- **Idle costs nothing.** Zero in-flight returns immediately; only a real stream
  makes anyone wait.
- **Bounded, and honest at the bound.** A stream can outlive any deadline, so the
  wait is capped (30 s default, 5 min ceiling — the admin server sets no
  `WriteTimeout`, so nothing else would stop a caller holding the request open).
  On timeout it restarts anyway and says `drained: false` with the count and a
  reason. Reporting a clean drain it could not verify would have a control plane
  record a graceful restart and never learn it interrupted someone.
- **`inflight: -1` means unknown**, not zero — a bridge with no session tracker
  wired cannot know what it is interrupting, and says so.

The wait is deliberately **not** tied to the request context: the restart was
already requested, and a control plane whose HTTP client gives up mid-drain still
wants the bounce.

The machinery is `updater.Tracker`, which the auto-installer has gated on since
PR #42. It simply was never wired into the admin restart path.

---

## Managed settings: hiding what the tenant does not own

`deployment.managedSettings` names settings whose value belongs to an external
control plane. A managed field is **hidden by the console and refused by the
PATCH** (403 `managed-setting`).

It exists because four of the restart-bound fields are not a choice a hosted
tenant gets to make at all:

| Field | Why it is not the tenant's |
|---|---|
| `listenAddress`, `adminAddress` | The control plane's binds. |
| `dlnaEnabled` | A cloud host has no LAN. DLNA is meaningless there. |
| `libraryWatchEnabled` | Object storage has no inotify. A provisioning decision. |

Rendering those as switches is worse than hiding them: **a control the operator
cannot act on is a control that will eventually be flipped, do nothing, and be
reported as a bug.**

Three rules:

- **Refused, never silently dropped.** "Reports success and changes nothing" is
  the exact failure the per-field report exists to remove; reintroducing it for
  managed fields would be a regression wearing a feature's clothes.
- **The refusal is atomic.** A patch mixing a managed field with a free one is
  refused whole, so a caller cannot half-apply and be told it worked.
- **Membership is by reflection over `settingsPatch`, not a hand-listed set.** A
  field added later is covered automatically; a list would leave the newest field
  silently changeable on a managed bridge with nothing to notice.
  `TestEveryPatchFieldCanBeManaged` pins it.

Empty (the default, and every self-hosted install) manages nothing and changes no
behaviour.

**The Player page's three writes are named here too** (B601, B612):
`playerEnabled` (`output.player.enabled`), `playerOpenHome`
(`output.player.openhome`) and `playerDevice` (`output.player.device`). They are
no `settingsPatch` fields, since the PATCH takes no player setting at all, so
the reflection above does not reach them: the page hides each control the list
names, and its route refuses it (403 `managed-setting`). **`playerEnabled` owns
`playerOpenHome`** (`managedSettingImplies` in internal/config): a list naming
the player's switch makes the OpenHome switch the control plane's too, with no
second entry, since what decides whether the player runs decides whether it is
exposed on the LAN; `playerOpenHome` alone owns nothing else. A public bridge,
the hosted shape, refuses all three whatever the list says.

**Two controls hide themselves without needing the list**, because public mode
already refuses them outright: `dlnaEnabled` (`startDLNAIfEnabled` returns early
when `IsPublic` — SSDP multicast has no meaning on a public VPS) and
`mdnsEnabled` (no LAN to advertise on). Both are hidden by `IsPublic`, derived,
no config. A control the bridge itself ignores is worse than no control: the
operator flips it, nothing happens, and the only explanation is a note they have
to read.

**`tailscaleMode` is deliberately NOT in that group.** It reads like a LAN
concern but is not refused in public mode — it is merely *defaulted* to
`disabled` when unset, and switching it to `cli`/`tsnet` genuinely works there.
Hiding it automatically would remove a working control. A hosted deployment that
does not want it should name it in `managedSettings`.

**There is no iOS half to this.** These are admin-surface settings; the iOS app's
per-bridge toggles are playlist backup, favorites and playback history, none of
which are in this set. A cloud tenant with `dlnaEnabled` forced off simply never
sees the `dlnaServer` health flag, which is already the right behaviour.

---

## Managed controls: the buttons, as against the fields

`deployment.managedControls` is the sibling list for operator **actions**, which
`managedSettings` cannot express — "restart this process" is not a field and has
no value. A managed control is hidden by the console and **refused by its
handler** (403 `managed_by_host`).

| Control | Endpoints | Why it is not the tenant's |
|---|---|---|
| `restart` | `POST /api/restart` | Lifecycle belongs to whoever supervises the unit. |
| `updates` | `POST /api/updates/{check,install,rollback}` | A fleet shares one binary path; an install here moves every tenant's version, or fails EROFS. |
| `roots` | `POST` / `DELETE /api/roots` | The handler accepts any absolute directory that exists, a NAS mount included, and the byte routes then serve what is under it. It refuses a folder that is or holds a set output folder (`upscale.variantsDir`, `upscale.tempDir`), one that nests with another library folder through a link, one that overlaps `upload.stagingDir`, and, on a bridge that takes music from another one, one that holds the file `upload.receiverProofFile` names, by the settings in force or by `bridge.yaml` itself; none of these keeps a library folder to one part of the host. |
| `variantsDir` | `POST /api/upscale/variants-dir` | Same shape, on the write side. |
| `backups` | `POST /api/backups` | Restoring one is a CLI command the reader cannot run; the host's own snapshots are the ones that would be restored from. |

Three rules, and they are not the same three as above:

- **The refusal is the boundary; the hiding is a courtesy.** Every one of these
  is a plain authenticated request a session holder can send by hand.
- **The gate is applied at the route table**, not inside the handler. The route
  table is where you go to ask what somebody with a session can do here.
- **An unrecognised name manages NOTHING and only warns at startup.** Refusing it
  would mean a binary rolled BACK during an incident fails to start for every
  tenant on the host, with `Restart=always` making it a loop. The typo guard
  therefore lives in the program that writes the file — the conductor's
  `internal/provision/managed_controls_test.go`, pinned in both directions
  against a copied name list.

`DeploymentConfig.IsManaged()` (any control listed) is the separate predicate for
surfaces that would otherwise hand the reader an instruction needing a shell on
the host: the two `bridge doctor` checks that are advice for whoever started the
process, `log-file-size`, the log export, and the Diagnostics `/metrics` pointer.

---

## What a control plane must restart for

**Eight fields. Everything else applies live.**

| Field | Why it stays restart-bound | Recommendation |
|---|---|---|
| `listenAddress` | The `/v1` listener bind | Provisioning-time setting |
| `adminAddress` | The admin listener bind | Provisioning-time setting |
| `dlnaEnabled` | HTTP listener + per-interface SSDP advertisers | Irrelevant to a cloud tenant: no LAN to advertise on |
| `libraryWatchEnabled` | fsnotify watcher behind a `scanWG` / `closing` drain guarding a SQLite-corruption vector | The one deliberate maybe — see below |
| `atlasEnabled` | An API field *and* a file-backed harvest state store; converting one half is what rule 1 forbids | Convertible, but as a whole-field lifecycle change |
| `cloudCopyEnabled` | The sign-in to 1-bit Cloud, its plan and its copy, started once with a share of the data directory's lock | Never on for a hosted bridge, which would copy a library in 1-bit Cloud into itself: a bridge that manages the `restart` control neither offers nor starts it |
| `tailscaleMode` | A change into `cli` or `tsnet` rewires the auto-pilot and the listener composition, and the built-in node of `tsnet` runs until the process ends. Only a change to `disabled` applies live, and only on a bridge that did not start with that node | Provisioning-time setting |
| `tailscaleUploadDiagnosticLogs` | A process-wide setting of Tailscale's code, applied as serve builds the embedded node and kept set until the process exits once a node ran with it off; upstream chooses the node's log transport as it starts | The operator's consent, provisioning-time; it applies at a process restart |

Two of them (`listenAddress`, `adminAddress`) will never convert, and
`tailscaleUploadDiagnosticLogs` stays with the process it is applied to, and its restart is a
new process. The rest are
**provisioning decisions per tenant rather than user-facing toggles**, so a
supervised restart at provision time costs nothing — which is why the stack
stopped here rather than taking on runtime pool teardown.

`upscaleEnabled` and `analysisEnabled` used to be listed here, reading
"`transcode.Pool` / `analyze.Pool` — enqueue / stop / publisher-drain ordering
has a history of production panics". **PR #781 made both live** and these rows
should have been deleted in the same commit: the pools are now constructed unconditionally and
never stopped before shutdown, and one shared live predicate gates the health
flag, the manifest variant gate and every enqueue path — which is exactly what
the per-field matrix above has said since. The header has counted **six** all
along; these two rows are what made it eight, and the arithmetic is the only
reason the drift was visible at all.

It mattered: this table is what a control plane reads when deciding whether a
setting can be offered to a tenant who is refused the `restart` control, and on
its old wording the answer for these two was "no — they would set a switch that
does nothing until someone restarts them". The true answer is `live`, with a
reason when the toolchain is missing, because a restart cannot install sox.

Do not read this table as the source of truth on its own:
`TestMatrixDocMatchesWhatTheHandlerReports` drives the real handler for every row
of the PER-FIELD MATRIX further up — not for this summary, which is prose and
drifted for exactly that reason. The answer the bridge gives is the answer the
control plane should trust; when the two disagree, the handler wins and this file
is wrong.

### When to reopen `libraryWatchEnabled`

If tenants mount storage **after** boot. There the periodic full scan becomes the
only discovery path and its latency is the tenant's first impression of the
product. `mdnsLifecycle` proves the shape works; what makes it a maybe rather
than a yes is that the drain contract guards a corruption vector, and a test for
that drain was once vacuous — it passed with the drain removed — until it was
rewritten around a hook that parks a dispatch at exactly the right instant.

## Tests that hold this together

| Test | Pins |
|---|---|
| `TestEveryPatchFieldIsReported` | Every field `settingsPatch` accepts comes back in the report. Catches a new field added without a report site — otherwise invisible, since it still saves and still answers 200. |
| `TestReportNamesAreRealPatchFields` | The other direction: no report site names a field the struct does not have. |
| `TestRestartRequiredIsDerivedFromTheFieldReport` | The legacy rollup stays in lockstep with the map. |
| `TestMixedPatchReportsPerFieldNotPerRequest` | The motivating case: one request, three different answers. |
| `TestReasonIsPresentOnlyWhenTheAnswerWasConditional` | `reason` on the conditional cases, absent on the static ones. |
| `TestFieldApplyWireShape` | Object values, `reason` omitted when empty (key-absence via a decoded map, never a substring probe). |
| `TestTrayBadgesAgreeWithWhatTheServerReports` | The UI badge agrees with what the server actually reports for that field — the check that makes a stale badge fail loudly when a field is converted. |
| `TestFeatureTrayRestartBadgesAgreeWithSettings` | The two UI predictions agree with each other. |
| `TestSettingsPageBadgesAgreeWithWhatTheServerReports` | The **Settings page's own** badges against what the handler reports. The two tray tests iterate TRAY rows and consult the page only for fields a tray contains, so a Settings-page-only field (`updateQuietHours`, `fingerprintApiKey`, the `enrichSource` picker) was invisible to both — all three kept a stale badge through the conversion PRs and shipped. Scrapes the page rather than a hand-listed set, so a badge on a new field is checked automatically. |
| `TestMatrixDocMatchesWhatTheHandlerReports` | **This file's matrix against the real handler**, row by row, plus every PATCH field having a row at all. A doc that has drifted is worse than no doc: it sends an operator to bounce a bridge that already applied the change, or tells a control plane a field is live when it is still waiting. |
| `TestSmartPlaylistsHealthFlagAndEndpointMoveTogether` | Rule 1 where it would actually break: `/v1/health` and the endpoint agree across all four combinations of wired × enabled. |
| `TestAcousticActiveGatesBothSites` | The fingerprint gate is checked at the skip-reason site too, so a disabled bridge does not report "no fingerprint match" for work that never ran. |
| `TestPacingFollowsTheLiveBase` | The politeness interval re-derives with the base — the one mistake in this area that reaches a third party. |
| `TestSweepLoopRereadsIntervalEveryIteration` | The provider is consulted per iteration, not cached — a provider read once is exactly as restart-bound as the duration it replaced. |
| `TestSweepLoopRearmDoesNotSweep` | A rearm re-reads the schedule and never runs the work. |
| `TestSweepLoopDormantIntervalIsResumable` | `0 → N` is observable, i.e. the loop parks rather than exits, and a loop dormant from the start takes no boot pass (it asserted one until 2026-10-02, backlog B209). |
| `TestSweepLoopDormantServesANudgeFromTheSettleWindow` | A nudge from the settle window is drained only by a boot pass that covers it; a dormant loop serves it instead. |
| `TestSweepLoopDormantClearsScheduledNext` | No stale "next run at …" after the cadence is disabled. |
| `TestCadenceChangeFiresTheRearm` | Which fields fire the rearm, and which correctly do not. |
| `TestUnchangedCadenceDoesNotFireTheRearm` | A same-value save cannot push the next run out by a full interval. |
| `TestLiveProvidersOverrideStaticOptions` / `TestLiveCheckIntervalIsClamped` / `TestNilLiveProvidersKeepStaticBehaviour` | The updater reads its three settings at decision time, clamped, without regressing callers that pass none. |
| `TestTheSettingsCarryTheUpdateCheckSwitch` / `TestServeTurnsUpdateChecksOffLiveAndShowsNoUpdate` / `TestServeStopsAnUpdateCheckUnderWayWhenChecksGoOff` | `updateCheckEnabled` is live end to end (backlog B761): the PATCH tells the updater once its change is published and never after a save that failed, and serve's updater, its console and `/v1/health` refuse, stop and show what the switch says. |
| `TestTurningTailscaleOffAnswersFromWhatTheProcessRuns` / `TestTurningTailscaleOffSaysTheBuiltInNodeStaysUntilARestart` / `TestTurningTailscaleOffStopsTheCLIHelperThatRuns` | A change of `tailscaleMode` to `disabled` is answered from what the process runs (backlog B1839): in the handler for each backend and for none, and in the real serve with the built-in node and with the cli auto-pilot. |

All of the above are negative-control-verified: each was run against a mutated
build and confirmed to fail. Two failure modes to watch for, both hit while
writing these:

- **A mutation that removes the only use of a symbol is a build break, not a
  control.** Treat that as "control invalid" and mutate differently — e.g.
  `(flag || true)` rather than deleting the flag's only reference.
- **A control that edits the wrong text is also invalid, and it looks like a
  pass.** Re-adding a badge with a first-match string replace hit the prose
  *"a free AcoustID application key"* instead of the label; the test correctly
  ignored it and reported green. Anchor the mutation on the thing the test
  actually reads.

And a third, about the tests rather than the controls: **a scraping test that
skips a field passes while checking nothing.** The page-badge test above
initially skipped all three defects it was written for, because its
value-generator had no case for string fields. Every scraper here carries a
minimum-count guard for that reason; when adding one, make it fail loudly on an
empty scrape rather than trusting the loop body.
