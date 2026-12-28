# Bridge deployment runbook (operator)

Extracted from CLAUDE.md to keep it out of always-loaded context. **Read this
before any production deploy** — covers home-pc (Windows), the operator bridge
(a home NUC since 2026-09-22) and the public demo on bridge.ars.md, and the
post-merge deploy flow.

> **Placeholders.** This repo is public, so live host coordinates are not committed.
> Substitute your own for `<WAN-IP>`, `<HOMEPC-SSH>`, `<HOMEPC-LAN-IP>`, `<VPS-SSH>`, and
> `<VPS-SSH-KEY>`. Keep the real values in `ops/coordinates.local.md` (gitignored) or your
> shell environment — see [`ops/README.md`](README.md). These values were committed in
> plaintext until 2026-07-20 and are still in git history, so treat the WAN endpoint as
> disclosed: **rotate the router port-forward** rather than relying on this scrub.

**Deploy scripts are git-tracked in [`deploy/`](../deploy/) — that is the source
of truth.** The copies on the hosts (home-pc Desktop) and in `/tmp` on the
workstation are synced FROM there, never edited in place (the 2026-06-01
cert-re-mint bug existed because the only copy lived on the host and drifted).
See [`deploy/README.md`](../deploy/README.md) for the script index + sync
contract. Routine update one-liners:
- **home-pc**: `ssh <HOMEPC-SSH> 'pwsh -NoProfile -Command -' < deploy/windows/update-bridge-windows.ps1` (cert-preserving; never re-mints)
- **bridge.ars.md**: this host runs only the public demo. A release deploy is the artifact procedure in the Demo bridge section, with `SVC=1-bit-bridge-demo` and `REMOTE_BIN=/usr/local/bin/bridge-demo`. Building `deploy/linux/deploy-bridge-vps.sh` from `main` is only a hotfix with no tag, still via `deploy/linux/.env.demo`; that build's `serverVersion` is a `git describe` string until the next tagged artifact. The script's defaults name the previous operator unit and binary. Coordinates live in the gitignored env file — the script ships no host defaults because `deploy/` is public.

## Production deployments

> **⚠️ The operator bridge moved (2026-09-22).** `bridge.ars.md` was replaced by
> a home NUC, reached over Tailscale as `<OPERATOR-SSH>`. The `bridge.ars.md`
> subsection below still describes a live host — it keeps running the **public
> demo** — but it is **no longer where the operator bridge lives**, so the
> "Step 3" post-merge target is now the NUC. Coordinates, unit name, paths and
> auth resolve in `ops/coordinates.local.md` as usual.
>
> Two things differ from the Azure host and both bite the tooling:
>
> - **Self-signed cert, so every health probe needs `curl -k`.**
>   `deploy/linux/deploy-bridge-vps.sh` polls `curl -s "$HEALTH_URL"` with no
>   `-k`, so on this host the poll can never match and the script exits 1 with
>   its rollback guidance AFTER a swap that actually succeeded. It does not roll
>   back, so nothing is broken — but the exit code lies. **Drive the manual form**
>   (cross-compile → scp `.new` → SHA gate → DETACHED swap → `setcap` → restart),
>   which is what the `bridge.ars.md` subsection documents, and verify with
>   `curl -sk` from the host over the ControlMaster.
> - **The library is a local USB SSD, not an rclone/B2 mount.** A full
>   re-extraction of 21,460 tracks took **under two minutes** on 2026-09-22
>   and **~70 s** on 2026-09-23, against the hours the B2-mounted VPS needed.
>   Don't carry the VPS's timing intuition over: size a re-extraction window
>   from the host's storage.
> - **`/tmp` here IS a tmpfs** (31 GB, RAM-backed), which is the opposite of
>   `bridge.ars.md` — and the `upscale.tempDir` note in that subsection says in
>   as many words to check this per host rather than assume it. `tempDir` is
>   set explicitly to `/home/arsenie/bridge-data/tmp`, on the disk-backed root,
>   so a faithful render staging ~5 GB cannot pressure RAM. **Don't clear that
>   setting on this host**: the empty default is "the OS temp dir", which here
>   means RAM. Verified 2026-09-23 with `findmnt /tmp`.

### home-pc (Windows, SSH `<HOMEPC-SSH>`)

Operator's home Windows machine. Reachable from the operator's macOS workstation via SSH (OpenSSH server, **session is auto-elevated to admin** — no UAC popup needed for `New-NetFirewallRule` etc.). PowerShell 7 (`pwsh`), Git, and Go are pre-installed. Tailscale runs in CLI mode (`tailscale.exe` on PATH). **Audio toolchain for the DSD → PCM renditions (`upscale.dsdRender.enabled`, PR #863):** `choco install ffmpeg` — the stock Chocolatey build carries the `dsd_*` and `dst` decoders; verify with `ffmpeg -hide_banner -decoders | findstr dsd_` (all FOUR `dsd_*` names — the runtime probe requires every one) and, separately, `ffmpeg -hide_banner -decoders | findstr " dst "`, since `dst` is its own capability and only DST-compressed DSDIFF depends on it, before flipping the flag, and `bridge doctor` (`dsd-render-toolchain`) names the install line when it is missing. Enabling the flag starts a sweep that reads every DSD track once, so do it when the library disk is not otherwise busy.

**Layout (committed by setup script):**

| Path | Purpose |
|---|---|
| `C:\1-bit-bridge\src\` | git clone of `acoseac/1-bit-bridge`, refreshed on each update |
| `C:\1-bit-bridge\bin\bridge.exe` | built binary (`go build` from `src\`, no CGO) |
| `C:\1-bit-bridge\data\bridge.yaml` | live config |
| `C:\1-bit-bridge\data\data\` | manifest DB + artwork cache + scan state |
| `C:\1-bit-bridge\data\serve.log` / `serve.err.log` | stdout / stderr from the scheduled-task launch |
| `F:\media\music` | library root |
| `E:\temp` | upscale + optimize variants storage (separate disk from library by design — variant generation is heavy I/O and shouldn't compete with the library drive) |

**Runtime ownership:** Scheduled Task `1-bit-bridge (home-pc)` running as `arsenie\Interactive`, triggered `AtLogOn`. Survives SSH disconnect / logout / reboot. **Old bridge service install (different exe path) is registered but stopped** — leave alone or remove manually if cleanup is wanted; the new task is the canonical runtime.

**⚠️ The admin-console Restart button likely strands the bridge on this host** (same incident class as the VPS `Restart=on-failure` outage of 2026-08-05 — see the bridge.ars.md section). `POST /api/restart` exits the process (with status 75 since backlog B201, which a Windows SERVICE's recovery actions now answer; a Scheduled Task has none), and a Windows Scheduled Task does not relaunch a process that exited on its own — Task Scheduler restart settings (`RestartCount`/`RestartInterval`) only fire on task *failure*, and no repo script configures even those. Recovery after a console restart: `restart-bridge-windows.ps1` over SSH. Unverified on the live host as of 2026-08-05 (host unreachable from the workstation at the time) — when next on the LAN, check `(Get-ScheduledTask -TaskName '1-bit-bridge (home-pc)').Settings` and either confirm the strand or record the on-host task's restart config here.

**Windows Defender Firewall rules** added by `firewall-bridge-windows.ps1`:
- `1-bit-bridge (C:\1-bit-bridge)` — inbound TCP 7788 (HTTPS)
- `1-bit-bridge (C:\1-bit-bridge) admin` — inbound TCP 7789 (admin console, loopback-only by bind but the rule is belt-and-braces)
- `1-bit-bridge (C:\1-bit-bridge) UDP` — inbound UDP 7788 (HTTP/3 / QUIC, per the PR #271 LAN HTTP/3 path)

All scoped to the exe path, NOT port-wide. Old rules at the legacy exe paths (`C:\users\arsenie\desktop\1-bit-bridge_0.1.2_windows_amd64\bridge.exe`, `C:\users\arsenie\src\1-bit-bridge\bridge.exe`, etc.) are still in the firewall — harmless but stale; nuke at the next cleanup pass.

**Endpoints advertised in `/v1/health`** (six total, in registration order):
- `https://<HOMEPC-LAN-IP>:7788` — LAN (Ethernet)
- `https://home-pc.local:7788` — mDNS
- `https://<HOMEPC-MAGICDNS>:7788` — **Tailscale magic-DNS** (Let's Encrypt cert via the SNI cert switcher + `*.ts.net` pinning bypass in `PinningDelegate.shouldSkipPinning`; this is the working remote-access path from iOS over cellular)
- `https://<HOMEPC-TAILSCALE-V4>:7788` — Tailscale IPv4 (CGNAT `100.64/10`; iOS skips per `isTailscaleCGNATURL` filter — expected, magic-DNS replaces it)
- `https://[<HOMEPC-TAILSCALE-V6>]:7788` — Tailscale IPv6 (ULA `fd7a:115c:a1e0::/48`)
- `https://<WAN-IP>:7788` — **WAN custom endpoint** (router port-forward 7788 → <HOMEPC-LAN-IP>:7788). Configured via `customEndpoints:` top-level YAML field. Public IP is RIPE-allocated (NOT CGNAT), so iOS will probe it normally.

**Cert SAN gotcha (re-discovered 2026-05-19):** `bridge init` mints the TLS cert against the **config at that moment**. If you edit `customEndpoints:` in `bridge.yaml` AFTER `init`, the cert's SAN list is stale and the first `serve` logs `WARN cert SANs are stale — missing_ips=[...]`. Run `bridge cert rotate --config ...\bridge.yaml --yes` after any customEndpoints edit. The fresh-install script flow gets this right because it rotates after the YAML edit; manual edits in the field need the same follow-up.

**Helper scripts on `C:\Users\arsenie\Desktop\`** (idempotent — re-runnable for updates):

Canonical source: [`deploy/windows/`](../deploy/windows/) — `scp deploy/windows/*.ps1 <HOMEPC-SSH>:C:/Users/arsenie/Desktop/` to sync before running.

| Script | Purpose |
|---|---|
| `update-bridge-windows.ps1` | **routine code update (use this for every merge)**: fast-forward `src` → `go build` → restart the scheduled task with the new program. A step that fails before the restart leaves the running bridge alone. **No `bridge init`, so cert + config + pairings are preserved.** |
| `setup-bridge-windows.ps1` | clone/pull → `go build` → **`bridge init` ONLY on a fresh install (no existing config)** → add `customEndpoints` + `upscale.variantsDir` to the YAML where they are missing (a folder saved in the console stays) → print cert info. **On an existing install it preserves the cert + config (no re-init)** — so a routine binary update does NOT re-mint the TLS cert and does NOT invalidate paired iOS devices. (Fixed 2026-06-01 — the prior version re-ran `init -force` on every run, silently re-minting the cert and breaking every pairing on what looked like a plain update.) |
| `rotate-cert-windows.ps1` | `bridge cert rotate` then restart (use after any `customEndpoints` edit to refresh SANs; **invalidates every paired iOS device's pinned fingerprint** — every device must re-pair) |
| `firewall-bridge-windows.ps1` | install the 3 inbound rules above (idempotent — removes pre-existing rules with the same DisplayName first) |
| `task-bridge-windows.ps1` | register the scheduled task + start it now; survives SSH disconnect / logout / reboot |
| `restart-bridge-windows.ps1` | restart the running bridge via the scheduled task (`Stop-ScheduledTask` + kill orphan + `Start-ScheduledTask`). Cheapest path for "I edited the YAML, kick the process". |
| `start-bridge-windows.ps1` | legacy foreground-start script — **don't use over SSH**, dies on session close. Kept for in-person interactive debugging only. Prefer the scheduled task. |

**Canonical update procedure** (from operator's macOS workstation):

```sh
# 1. Push the script files if you've changed them locally (they live in /tmp/ on macOS).
scp /tmp/setup-bridge-windows.ps1 \
    /tmp/rotate-cert-windows.ps1 \
    /tmp/firewall-bridge-windows.ps1 \
    /tmp/task-bridge-windows.ps1 \
    <HOMEPC-SSH>:C:/Users/arsenie/Desktop/

# 2. Re-run setup (pulls latest origin/main, rebuilds, adds to the YAML only
#    what is missing — but does NOT touch the cert unless you also pass
#    `-force` to bridge init). If it ends with an error, stop here.
ssh <HOMEPC-SSH> 'pwsh -NoLogo -NoProfile -ExecutionPolicy Bypass \
    -File C:\Users\arsenie\Desktop\setup-bridge-windows.ps1'

# 3. Restart via the scheduled task (already registered — this just kicks it).
ssh <HOMEPC-SSH> 'pwsh -NoLogo -NoProfile -ExecutionPolicy Bypass \
    -File C:\Users\arsenie\Desktop\task-bridge-windows.ps1'

# 4. Verify from LAN.
curl -sS -k --max-time 10 https://<HOMEPC-LAN-IP>:7788/v1/health | jq .serverVersion
```

**Just restart (no rebuild)** — after a YAML edit or to recover from a wedged process:

```sh
ssh <HOMEPC-SSH> 'pwsh -NoLogo -NoProfile -ExecutionPolicy Bypass \
    -File C:\Users\arsenie\Desktop\restart-bridge-windows.ps1'
```

Or inline without the script:

```sh
ssh <HOMEPC-SSH> \
    'pwsh -Command "Stop-ScheduledTask -TaskName ''1-bit-bridge (home-pc)''; Start-Sleep 1; Start-ScheduledTask -TaskName ''1-bit-bridge (home-pc)''"'
```

**Don't reintroduce `Start-Process -RedirectStandardOutput` for the bridge serve** on Windows over SSH — `RedirectStandardOutput` flips `UseShellExecute=false` which makes the bridge a true subprocess of the SSH-launched pwsh, and the bridge dies when SSH disconnects. Use the scheduled task (`task-bridge-windows.ps1`); it spawns detached at the OS level. The bridge silently dying after a fresh install over SSH was the symptom — listener log lines wrote fine, then nothing, then `Get-Process bridge` returned empty (Burned 2026-05-19 during the post-PR-#276 deployment).

**Don't reintroduce `Start-Process -Verb RunAs` for the firewall script** assuming a UAC popup will appear over SSH — UAC popups pop on the **physical Windows desktop**, not in the SSH session. On `home-pc` the SSH session is already admin-elevated by default so the elevation branch is a no-op, but the script still has it as a fallback for any future host where SSH is non-elevated.

**Multiple desktop network categories on Windows**: `Get-NetConnectionProfile` may report multiple connections (Ethernet "ORBI16 2" → Public, Tailscale → Private). Firewall rules added via `firewall-bridge-windows.ps1` target ALL three profiles (`Domain,Private,Public`) by design — without `Public` the Ethernet LAN would still be blocked even though it's the active surface. Don't narrow the profile scope without checking `Get-NetConnectionProfile` first.

**zsh `echo` mangles `\b` in PowerShell paths sent via `-EncodedCommand`.** When piping a PowerShell script to PowerShell `-EncodedCommand` over SSH (the only sane way to avoid layered single-/double-quote escaping between zsh → CMD → pwsh), the natural pipeline is `echo -n "$PS" | iconv -f UTF-8 -t UTF-16LE | base64 | tr -d '\n'`. **`echo -n` on macOS zsh processes backslash escapes by default** (POSIX-noncompliant, zsh-historical behaviour), so any Windows path with `\b` — `C:\1-bit-bridge\bin`, `\bridge.exe`, `\backups` — gets `\b` collapsed to a literal 0x08 byte (backspace) BEFORE the base64 layer. PowerShell then receives a string with embedded BS control characters and fails with a `Test-Path` / `Rename-Item` error like `missing C:\1-bit-bridge_x0008_in\bridge.exe.new` (PowerShell's error formatter renders the BS byte as `_x0008_`). The failure mode is invisible at the source — single-quoted PowerShell strings don't help because the mangling happens in zsh, not PowerShell. **Always use `printf '%s' "$PS"` instead of `echo -n "$PS"`** as the first stage of the pipeline. `printf '%s'` is POSIX-defined to emit bytes verbatim. Bash's `echo` happens to default to non-interpret on macOS, but zsh is the default Mac shell now — code for zsh. Burned 2026-05-22 during the post-PR-#285 home-pc deploy: the rename step silently truncated three different paths until I switched the pipeline to `printf`.

### bridge.ars.md (Linux VPS — previous operator install; the public demo since 2026-09-22)

The operator bridge moved to the NUC on 2026-09-22. This host now runs only the public demo. The coordinates and the update steps below are the previous operator install (`/usr/local/bin/bridge`, unit `1-bit-bridge`), which is still on the VPS. The NUC takes the manual form of those steps, with paths from `ops/coordinates.local.md`. A release deploy of the demo is the artifact procedure in the Demo bridge section.

The previous install was a public-internet bridge in `deployment.mode: public` against a Backblaze B2 bucket mounted via rclone. Stood up 2026-05-24 (steps 1–11 of the post-PR-#296 deployment plan — iOS pairing deferred until the iOS Mirror PR for `PinningDelegate.shouldSkipPinning` extension lands; see `~/Desktop/to-do/2026-05-24-ios-mirror-public-vps-pinning-exemption.md`).

**Coordinates:**

| Item | Value |
|---|---|
| SSH | `ssh -i ~/.ssh/<VPS-SSH-KEY> <VPS-SSH>` (key was copied from `~/Downloads/<VPS-SSH-KEY>.pem`, perms 0600) |
| Default shell | bash (Linux) |
| Service manager | systemd |
| Binary path | `/usr/local/bin/bridge` (setcap `cap_net_bind_service=+ep` for non-root :443 bind) |
| Config path | `/home/arsenie/bridge-data/bridge.yaml` (parent 0700, file 0600) |
| Data dir | `/home/arsenie/bridge-data/data/` (adminauth.json, server.crt/.key, acme/, backups/) |
| Library mount | `/mnt/music` (rclone B2 FUSE, `--read-only --vfs-cache-mode full --vfs-cache-max-size 5G`) |
| Log | `journalctl -u 1-bit-bridge` (systemd journal — no separate file) |
| Public endpoint | `https://bridge.ars.md/` (autocert direct-TLS on :443) |
| Admin endpoint | **`https://bridge.ars.md:7790/`** (autocert + adminauth session cookie). Since 2026-09-16 **`:7789` on this host is HAProxy's tenant-console frontend** (`<id>.cloud.1-bit.app`, by Host, under the `*.cloud.1-bit.app` wildcard) — opening `bridge.ars.md:7789` gets that certificate and a `421`, which reads as "wrong certificate" in a browser. This row said `:7789` until 2026-09-18. |

**systemd units:**

| Unit | Notes |
|---|---|
| `rclone-music.service` | `Type=notify`, `User=arsenie`, mounts `b2-music:1bitbucket` → `/mnt/music`. Bridge `Requires=` this so a failed mount blocks the bridge from starting (avoids the FUSE-drop deletion-pass trap). |
| `1-bit-bridge.service` | `Type=simple`, `User=arsenie`, `Requires=rclone-music.service`, `AmbientCapabilities=CAP_NET_BIND_SERVICE`, `Restart=always` (NOT `on-failure` — see the console-restart note below), `ProtectSystem=full` (via the `variants.conf` drop-in — see the sandbox note below) + `ReadWritePaths=/home/arsenie/bridge-data`. |
| `~/.config/rclone/rclone.conf` | `b2-music` backend defined as `s3` (NOT `b2` — bucket-scoped keys fail on the b2 backend); endpoint `s3.eu-central-003.backblazeb2.com`, `provider=Other`. Operator wrote it via `rclone config create` on the host — secrets never traverse this assistant or the local workstation. |

**`Restart=always` is load-bearing for the admin-console Restart button (changed from `on-failure` 2026-08-05 after an outage).** `POST /api/restart` routes through the same graceful-shutdown closure as SIGTERM and **exits 0** — the design relies on the service manager to bring the process back up. `Restart=on-failure` ignores clean exits, so every web-console restart ended as a permanent shutdown (bridge down until a manual `systemctl start`; that is exactly what happened at 02:50 UTC on 2026-08-05). `Restart=always` also covers the auto-updater's install path, which exits the same way. Explicit `systemctl stop` / `restart` are unaffected — systemd never auto-restarts after its own stop job. Don't revert to `on-failure`.

**systemd sandbox vs the FUSE mounts (changed 2026-07-16 — read before touching the unit).** The admin console generates variants IN-DAEMON (PRs #435+/#504; the surface was the Library Inspector until 2026-08-24 and is now Browse — album, artist and folder panels — plus the Roots page), so `/mnt/bridge-variants` must be WRITABLE for the service. The original unit used `ProtectSystem=strict` + a `ReadOnlyPaths=/mnt/bridge-variants` drop-in ("CLI-only generation, RO is sufficient") — with that config every in-daemon Generate batch failed with `sox FAIL … Read-only file system` (field-reported 2026-07-16; the 167 GB of pre-existing optimized variants were written by CLI runs OUTSIDE the sandbox, which is why this never surfaced before). Two hard-won facts about the fix:

- **systemd CANNOT bind these user-FUSE rclone mounts into the sandbox at all.** `ReadWritePaths=/mnt/bridge-variants` crash-loops the service with `Failed to set up mount namespacing: … Permission denied` — pid-1 (root) can't traverse an rclone mount that lacks `allow_other`. The deceptive part: `ReadOnlyPaths=/mnt/music` *appeared* to work under `ProtectSystem=strict` only because it was a NO-OP there (everything was already read-only, so systemd skipped the bind); the moment `ProtectSystem=full` made it a real bind, it failed the same way.
- **Current shape** (in `/etc/systemd/system/1-bit-bridge.service.d/variants.conf`): `ProtectSystem=full` (only `/usr` `/boot` `/efi` `/etc` read-only — no `/mnt` binds needed) + `ReadOnlyPaths=` (clears the music bind). Library protection does NOT regress: `/mnt/music` is mounted read-only by `rclone-music.service` itself (`ro` mount option) — the mount is the enforcement, not the sandbox. `/mnt/bridge-variants` writes are governed by FUSE perms (`user_id=1000` = the service user). Verified post-change from inside the service's own namespace: variants writable, music still EROFS.
- Don't reintroduce `ProtectSystem=strict` or any `/mnt` path in `ReadOnlyPaths`/`ReadWritePaths` without re-testing a service restart — the failure mode is a crash-loop (status=226/NAMESPACE), i.e. a full outage, not a degraded feature. The alternative path (enabling `allow_other` on the rclone mounts + `user_allow_other` in `/etc/fuse.conf`) would let real binds work but touches the mount units; deliberately not taken.

**Firewall posture — the Azure NSG (`1bitbridge-nsg`) is the allowlist; ufw is not a gate.** `sudo ufw status numbered` on 2026-09-18: `ALLOW IN Anywhere` for OpenSSH, 80/tcp, 443/tcp+udp, 7789/tcp, 7790/tcp and 8443/tcp, v4 and v6 — nothing is source-restricted there any more (it was, until the NSG took that over on 2026-09-16). Editing ufw from a new IP therefore changes nothing.
- `22/tcp` (SSH) — **NSG source-allowlisted to the operator's ranges**.
- `7790/tcp` (the operator's admin console) — **NSG source-allowlisted to the operator's ranges**. `7789/tcp` (HAProxy's tenant-console frontend) and `8443/tcp` (the tenant API passthrough) are open to Any.
- `443/tcp` + `443/udp` (HTTPS + HTTP/3) — open to the internet (the public API + autocert TLS-ALPN-01 challenge land here).

**Connection-issues debugging hint**: if SSH or admin-console access starts failing intermittently, **check whether the operator's public IP has changed** (residential CGNAT rotation, switching networks, VPN flip). The `:22` and `:7790` allowlists live in the Azure NSG and are keyed on the operator's ranges; ufw allows both ports from anywhere (verified 2026-09-18), so editing ufw changes nothing. The fix is to add the new source range to the NSG rules; the bridge itself doesn't care. Public-internet :443 access is unaffected by IP changes — if iOS clients can still reach `/v1/health` but you can't SSH, that's the whitelist class of issue.

**Host audio toolchain (upscale + analysis):** because this host runs the audio-analysis feature (and can run upscale/optimize), it needs the audio toolchain installed via apt: `sudo apt install sox libsox-fmt-all ffmpeg`. `sox` drives the offline upscale/optimize pipeline and is the primary analysis decoder; **`libsox-fmt-all` supplies FLAC** — Debian/Ubuntu split it into a separate plugin package and the bridge forces `-t flac`, so plain `sox` alone fails the `internal/doctor` FLAC check; `ffmpeg`/`ffprobe` are the analysis fallback decoder for AAC/m4a that sox can't open, and — since PR #863 — the decoder for the DSD → PCM renditions (`upscale.dsdRender.enabled`): the apt build carries the `dsd_*` + `dst` decoders (verify with `ffmpeg -hide_banner -decoders | grep -E ' dsd_| dst '`; `bridge doctor`'s `dsd-render-toolchain` check says the same). Rendering scratch goes to `upscale.tempDir` (default under the system temp dir) — keep it on LOCAL disk, never on the B2 FUSE mount, and mind that a faithful 176.4 kHz render of an hour-long track stages ~5 GB there. The three prerequisites degrade INDEPENDENTLY, so read `bridge doctor` rather than assuming one verdict covers them: no `sox` (or no FLAC handler) turns `upscale.enabled` off at `bridge serve` startup and takes `analysis.enabled`'s primary decoder with it (the LookPath probe logs a `disabling` line); an `ffmpeg` missing any of the four `dsd_*` decoders leaves `upscale.dsdRender.enabled` written but INERT — `/v1/health` stops advertising `dsdRender` and every DSD job is refused with a typed error — while PCM upscaling carries on unaffected; and an `ffmpeg` that has the `dsd_*` decoders but not `dst` renders plain DSF/DFF normally and skips only DST-compressed DSDIFF. This is a systemd/apt-host prerequisite only — the Docker image bundles the same toolchain by default (see [`docs/docker.md`](docker.md)).

**Set `upscale.tempDir` EXPLICITLY on this host — do not leave it empty.** The unit runs `PrivateTmp=yes`, so an empty `tempDir` (the "OS temp dir" default) puts the daemon's Stage A scratch inside a per-service mount namespace that **no CLI process can see**. `bridge --gc`'s `PurgeStaleRenderScratch` then sweeps the *real* `/tmp` and never the daemon's, so the one cleanup path for scratch orphaned by a SIGKILL or power loss silently covers nothing. (systemd wipes the private tmp on every restart, which is a second net, but it only fires on a restart.) `bridge.ars.md` is set to `/home/arsenie/bridge-data/tmp` — inside the unit's `ReadWritePaths` carve-out, on the same local ext4 root as `/tmp` (checked: `/tmp` here is **not** a separate tmpfs, so it is disk-backed either way and a multi-GB scratch cannot pressure RAM — verify with `findmnt /tmp` before assuming this on another host), and unambiguously not the B2 mount. The render creates the `1-bit-bridge-render/` subdirectory itself via `MkdirAll`, so only the parent needs to exist and be writable.

**Host fingerprint toolchain (acoustic fingerprinting):** the fallback shells out to
`fpcalc` (Chromaprint), which is a *separate* dependency from sox — it links its own
FFmpeg and is unaffected by the `libsox-fmt-all` split above. Install per OS:

| OS | Command |
|---|---|
| Debian/Ubuntu | `sudo apt install libchromaprint-tools` |
| macOS | `brew install chromaprint` |
| Windows | `winget install AcoustID.Chromaprint` |
| Alpine / Docker | bundled in the image (`apk add chromaprint`) |

Two traps. **The Debian binary lives in `-tools`, not `libchromaprint1`** — the same
split-package shape as `sox` / `libsox-fmt-all`, and installing the library alone
leaves `fpcalc` absent. **On Windows, winget edits the machine PATH but an existing
shell keeps the old one**, so a fresh SSH session sees no `fpcalc` until it
reconnects; `$env:LOCALAPPDATA\Microsoft\WinGet\Links` is where it lands.

Fingerprinting also needs two free AcoustID keys. The **application key** names the
program that asks (https://acoustid.org/new-application) and is set as
`ACOUSTID_API_KEY` or `fingerprint.apiKey`; the **user key** names the operator, who
copies it, signed in, from https://acoustid.org/api-key, and is set as
`ACOUSTID_USER_KEY` or `fingerprint.userKey`. Both can be saved in the console's
Settings too, where they apply at once; a variable that is set wins over the file. A
container must be recreated for a changed variable (`docker compose up -d`, or a new
`docker run`): a restart keeps the environment it was created with. With the feature
enabled but `fpcalc` or the application key missing the bridge boots normally and
disables it with one stderr line. Without a user key it runs, and from 1 January 2027
AcoustID refuses its lookups. `bridge doctor`'s `fingerprint-toolchain` check is the
durable place to see why: it fails for the first two and warns for the user key.

**Cost note for `bridge.ars.md` specifically.** Its library is an rclone/B2 FUSE
mount, and fingerprinting decodes the first 120s of each candidate. rclone's default
`--vfs-read-chunk-size` (128 MiB) exceeds every music file, so the first read pulls
the **whole object** — `fingerprint.lengthSeconds` is a CPU lever, not an egress one.
Egress itself is cheap against B2's 3x-stored free allowance; the real cost is cache
thrash, since streaming a large backlog through the bounded VFS cache evicts whatever
is actually being listened to. Hence `fingerprint.maxPerRun` (default 500) and
`workers: 1`. Measure a sample with `rclone rc vfs/stats` before enabling it there.

**Helper scripts**: none on the host today — operator runs setup commands directly during install. Update flow uses the cross-compile + `scp .new` + two-step rename + `systemctl restart` pattern from "Step 2 — Windows production bridge" below, adapted for Linux (see canonical deploy procedure below).

**Canonical update procedure** (from the operator's macOS workstation). These steps update `/usr/local/bin/bridge` and unit `1-bit-bridge`. On this VPS that is the previous operator install, left in place when the operator bridge moved to the NUC on 2026-09-22. Do not run them as the current operator deploy, and do not use them for the demo. The operator bridge is the NUC: drive it by hand with the manual form below (the script cannot verify a self-signed host; every health probe needs `curl -k`), with paths from `ops/coordinates.local.md`. The demo's release deploy is the artifact procedure in the Demo bridge section.

The scripted form is [`deploy/linux/deploy-bridge-vps.sh`](../deploy/linux/deploy-bridge-vps.sh) (cross-compile → SHA-gated upload → detached swap → `setcap` → restart → health-polled verify → prune); the manual steps below are what it runs. **Prefer the script** on a host that serves a certificate `curl` verifies and is meant to track `main` — it retries the health poll and prunes old backups. The manual form is for the NUC and for driving a step by hand, and it must keep the same detached dispatch to be safe:

```sh
# 1. Cross-compile against current main.
git checkout main && git pull --ff-only
GOOS=linux GOARCH=amd64 go build -tags ts_omit_webclient,ts_omit_debugeventbus \
  -ldflags "-s -w -X github.com/acoseac/1-bit-bridge/internal/version.ServerVersion=$(git describe --tags --always)" \
  -o dist/bridge-linux-amd64 ./cmd/bridge

# 2. Upload as .new + verify SHA-256 BEFORE swap (so a truncated upload
#    can't replace a working binary).
scp -i ~/.ssh/<VPS-SSH-KEY> dist/bridge-linux-amd64 \
    <VPS-SSH>:/tmp/bridge.new
shasum -a 256 dist/bridge-linux-amd64                                                                 # local
ssh -i ~/.ssh/<VPS-SSH-KEY> <VPS-SSH> 'sha256sum /tmp/bridge.new'                        # remote

# 3. Two-step rename swap + restart, DISPATCHED DETACHED so a dropped SSH
#    channel cannot kill the swap between the two `mv`s (see the note below —
#    do NOT run these inline over the channel). Keeps the .old-<ts> backup.
ssh -i ~/.ssh/<VPS-SSH-KEY> <VPS-SSH> "cat > /tmp/bridge-swap.sh" <<'EOS'
set -e
TS=$(date +%Y%m%d-%H%M%S)
sudo mv /usr/local/bin/bridge /usr/local/bin/bridge.old-$TS
sudo mv /tmp/bridge.new /usr/local/bin/bridge
sudo chmod +x /usr/local/bin/bridge
sudo setcap cap_net_bind_service=+ep /usr/local/bin/bridge
sudo systemctl restart 1-bit-bridge
sleep 3
echo "active: $(systemctl is-active 1-bit-bridge)"
echo "SWAP_DONE backup=/usr/local/bin/bridge.old-$TS"
EOS
ssh -i ~/.ssh/<VPS-SSH-KEY> <VPS-SSH> \
  'setsid nohup bash /tmp/bridge-swap.sh > /tmp/bridge-swap.log 2>&1 < /dev/null &'

# 4. Verify over :443, which is open to everyone — so this works even if SSH
#    is filtered right now, and needs no second SSH round trip.
curl -s https://bridge.ars.md/v1/health | jq '.serverVersion, .leCertNotAfter'
```

**Leave the `bridge.old-<ts>` backup ~24h** so a regression caught later has one-step rollback (`sudo mv /usr/local/bin/bridge /usr/local/bin/bridge.broken && sudo mv /usr/local/bin/bridge.old-<ts> /usr/local/bin/bridge && sudo systemctl restart 1-bit-bridge`).

**⚠️ A BINARY ROLLBACK MUST REVERT THE CONFIG IN THE SAME STEP WHENEVER THE DEPLOY ADDED A CONFIG KEY — ROLLING BACK PAST A CONFIG KEY CRASH-LOOPS THE SERVICE.** The loader is strict (`dec.KnownFields(true)` — a typo-catcher, so an unknown YAML key *fails the load*, it does not warn), and the unit is `Restart=always`. So an older binary meeting a newer config does not start, retries every 5 s, and the bridge is down — while `/usr/local/bin/bridge` looks perfectly fine and the rollback command above reports success. The one-step rollback in the previous paragraph is correct only for a deploy that changed no config. Concretely, `v0.1.9-154` (2026-09-08) introduced `upscale.dsdRender` and `upscale.tempDir`, so rolling back to `v0.1.9-149` or earlier requires the config backup too — and the [release deploy ledger](#release-deploy-ledger) below records every key each later deploy added:

```bash
# Rollback for a deploy that ALSO added config keys. Config FIRST — while the
# new binary is still running and can still read the new config, so there is no
# window where the running binary and the on-disk config disagree.
ls -1t /home/arsenie/bridge-data/bridge.yaml.bak-*   # the deploy leaves one per config change
cp -p /home/arsenie/bridge-data/bridge.yaml.bak-<ts> /home/arsenie/bridge-data/bridge.yaml
sudo mv /usr/local/bin/bridge /usr/local/bin/bridge.broken
sudo mv /usr/local/bin/bridge.old-<ts> /usr/local/bin/bridge
sudo setcap cap_net_bind_service=+ep /usr/local/bin/bridge   # the swap drops the file capability
sudo systemctl restart 1-bit-bridge
systemctl is-active 1-bit-bridge && curl -s https://bridge.ars.md/v1/health | jq '.serverVersion'
```

**Validate a config edit BEFORE restarting, never after** — `bridge doctor --config <path>` loads and validates it in a throwaway process, so a bad key is a non-zero exit (its `config-file` line FAILs and names the key) against a service that is still happily serving, and so is a `--config` path that is not there (a typo'd path used to grade defaults instead). That holds from #985 on. Before it, doctor dropped a config it could not load and graded defaults: "all clear", exit 0, on exactly the typo this step exists to catch. Run it as the service's user, or with read access to the file: a config doctor cannot READ is only a warn, since that is a fact about the run, not the file. From #1022 on, a config that did not load (unreadable, not there, or with a bad key) leaves the `port-api` / `port-admin` lines reading "not checked"; before, they graded 7788 / 7789 with no pid file and FAILed "another process owns this port" against the service's own listeners. Run as another user who cannot read the file, `config-dir` reads "not checked" too from #1023 on; before, its write probe FAILed as that user, so such a run exited 1 for a reason that was not about the config. A user who CAN read the file but not write its directory still gets config-dir's FAIL ("not writable"), and that line is about the run as well: the config's verdict is the `config-file` line. From #1029 on, an edit that moves `listenAddress` or `adminAddress` to a port another process holds is a FAIL too, while the old bridge still runs, wherever doctor can read that bridge's descriptors: on Windows always, and on Linux when it runs as the service's user. Before, that line read ok (on Linux, where the holder ran as the user running doctor) or warned, and doctor exited 0 either way. **On macOS** it is a FAIL from #1034 on, when doctor runs as the service's user or as root: lsof then lists the running bridge's own listeners, and the hint names them (the old ports), none on the new one. Before, it warned, exit 0. Run from inside a sandbox that denies process info (an App-Store terminal's, an agent's), lsof lists no process at all, so there the line still warns, as it does for a bridge that runs as another user. **On a capability-bound bridge (the NUC)** the service's user cannot read that bridge's descriptors (it runs with dumpable=0). From #1030 on, doctor FAILs such an edit anyway when every process holding the new port is one the service's user CAN read (its own processes, which are dumpable): those holders hold every listener on the port, so the bridge holds none. Before, a holder running as the service's user read ok. From #1032 on it FAILs too when the holder runs as ANOTHER user, root's daemon included (the likelier shape on the NUC), which the service's user cannot read: the socket tables say which uid created each listener, the bridge creates its own as its own uid, and a listener another uid created is not the bridge's. Before, that shape warned, exit 0. From #1033 on it FAILs too when the holder runs as the service's OWN user but the service's user cannot read it either (another capability-bound binary of that user, or one of its processes in another group), provided it runs in another cgroup than the bridge: another systemd unit, a container, or another login session. The kernel reports the cgroup each listener was created in (what `ss -ltn --cgroup` shows), and the bridge creates its own in its unit's. Before, that shape read ok, exit 0. **Two shapes doctor still cannot tell from the bridge**: such a holder INSIDE the bridge's own cgroup (a second process the bridge's unit starts, or one started from the same login session as a hand-started bridge) reads ok, and on a host whose `/proc` is mounted with `hidepid=1` or `2` a holder of another user still warns, since hidepid hides the bridge's status too. A bridge that root has moved into another cgroup by hand after it started (writing its pid into another cgroup's `cgroup.procs`) FAILs its own ports from #1033 on, the hint naming both cgroups; a restart clears it. So when an edit MOVES a port, read that port's line rather than the verdict: the running bridge is still on the old port, so the new one must read `free (:<port>)`, and anything else there is another process, whatever doctor attributes it to. Check such a port by hand (`ss -ltnp --cgroup 'sport = :<port>'` as root) before restarting. Restarting first turns the same typo into a crash-loop you then have to diagnose from the journal. For the same reason, **deploy the binary first and edit the config second** when a release adds keys: the running (old) binary never sees a key it does not know, and the deploy stays independently verifiable before any behaviour changes.

**The script prunes those backups itself, but only AFTER health confirms the new binary serves traffic** (`KEEP_BACKUPS`, default 2 — the immediate rollback plus one behind it). Pruning earlier could delete the rollback path while it is still the thing you need. Two details are load-bearing:

- **Sorted by the NAME's timestamp, never `ls -t`.** The name carries the *swap* time; mtime carries the local *build* time, and they disagree routinely (a binary built at 10:23 and deployed at 11:49). Verified against a fixture whose mtimes run opposite to its names: an `ls -t` prune deletes **exactly the two newest** backups and keeps the two oldest.
- **A prune failure is a warning, not a deploy failure.** The deploy is already verified at that point, and this host's SSH flaps (below). Re-running the script prunes on the next pass.

**Why this matters: the backups compete with the rclone VFS cache for the root disk.** They accumulate at ~44 MB per deploy and were never pruned before 2026-08-17, when 100 of them held **4.1 GB of the 29 GB root — 85% full, 4.3 GB free**. The mount runs `--vfs-cache-max-size 5G`, so the cache could not have reached its configured size, and the SQLite DB plus `data/backups/` share that same disk. Pruning to two took it to 71% / 8.2 GB free. If free space is under ~6 GB here, check for accumulated `bridge.old-*` before suspecting the library mount.

**`journalctl -p warning` FINDS NOTHING for either bridge — grep the text instead.** The
bridge writes every slog level to stderr, and systemd stamps a journal priority from the
*stream*, not from the `level=` field inside the line. So `-p warning` filters on a
priority the bridge never sets, and returns zero however bad things are. Measured on
bridge.1-bit.app, same 24 h window:

| Query | Hits |
|---|---|
| `journalctl -u 1-bit-bridge -p warning` | **0** |
| `journalctl -u 1-bit-bridge \| grep -c 'level=WARN'` | **1325** |
| `journalctl -u 1-bit-bridge \| grep -c 'level=ERROR'` | 0 |

This is a health check that looks like it passed. Use:

```sh
journalctl -u 1-bit-bridge --since '-24h' --no-pager | grep -c -E 'level=INFO|"level":"INFO"'    # the control: must be > 0
journalctl -u 1-bit-bridge --since '-24h' --no-pager | grep -c -E 'level=ERROR|"level":"ERROR"'
journalctl -u 1-bit-bridge --since '-24h' --no-pager | grep -E 'level=WARN|"level":"WARN"' | grep -v -E 'component=http|"component":"http"'    # lists them: read each one, don't just count
```

**The hosts do not all log the same format, so the grep matches both, and the INFO count is its positive control** (backlog B455, 2026-10-18). The demo logs slog's text form (`level=WARN`, measured above), and the NUC logs JSON (`"level":"WARN"`). A text-only grep on the NUC returned 0 ERROR and 0 WARN however bad things were: its real 24 h baseline on 2026-10-18 was 0 ERROR and 184 WARN, all `GET /v1/artist-image` 404 access lines. So the ledger's earlier "0 WARN" figures for the NUC were probably measured blind. home-pc's format is not yet measured (it was offline from 2026-10-18). On any host, a zero is a result only when the INFO count above it is not.

The `component=http` exclusion matters on a public host: those 1325 WARNs are all 404s
from internet scanners probing `:443` (`GET /`, `/favicon.ico`, `/api/v2/static/not.found`)
— expected noise, and they drown any real warning in an unfiltered grep. A bridge behind
a LAN or a whitelist sees none of it, so don't port the exclusion there by reflex.
(Found 2026-08-26 while health-checking the demo bridge, after using `-p warning` on
bridge.ars.md and reporting a clean result the query could not have established. That
one happened to be clean; the check hadn't shown it.)

**Don't `journalctl --vacuum-time` aggressively** during a debug loop — bridge logs are the only forensic surface (no separate log file path). 7-day default retention is fine; cut tighter only when disk pressure is real.

**The swap is dispatched DETACHED (`setsid nohup`), and the verification polls `:443` rather than SSH.** Run inline over the SSH channel, the swap dies wherever the connection dies — and the window between the two `mv`s is the one state with **no binary at `/usr/local/bin/bridge`**. The running process survives on its held inode, so nothing looks wrong until the next restart, which then fails under `Restart=always` and takes the bridge down. On 2026-08-17 a deploy dropped exactly inside step 4; it happened to die *before* the first `mv`, which was luck. Diagnose an interrupted swap by comparing `/usr/local/bin/bridge version` against `/tmp/bridge.new version` and checking whether a `bridge.old-<today's ts>` exists — if the newest backup predates the attempt, the first `mv` never ran and nothing is broken. Progress lands in `/tmp/bridge-swap.log` on the host.

**Previous operator install, cli-mode-only.** Tailscale is NOT installed on this VPS; `cfg.Tailscale.Mode` was `disabled`. While this host was the operator bridge it advertised a single `https://bridge.ars.md/` endpoint, and that was the only path iOS clients could use post-pairing. The operator bridge is the NUC since 2026-09-22, and `https://bridge.ars.md` no longer answers as a bridge. Adding Tailscale on this VPS stays out of scope.

**Update reminder.** The operator bridge is the NUC since 2026-09-22, not this host. Bring the NUC up to current `main` after every merged runtime-behavior PR, by the manual form, alongside the local fixture (step 1) and home-pc (step 2). This VPS runs only the public demo. A release deploy is the artifact procedure in the Demo bridge section, and a `main` build of the deploy script is only a hotfix with no tag. Docs-only / test-only merges can skip. See [Post-merge deployment](#post-merge-deployment).

**UDP buffer cap for HTTP/3** (`/etc/sysctl.d/999-bridge-quic.conf`, applied 2026-05-24). quic-go asks the kernel for 7 MB receive+send buffers at UDP-bind time; Linux's default 2 MB cap clamps that and logs the well-known `failed to increase receive buffer size (wanted: 7168 kiB, got 2048 kiB)` INFO line at boot. Raising `net.core.rmem_max` + `net.core.wmem_max` to 7340032 silences the warning AND lets quic-go actually use the headroom (which materially improves HTTP/3 throughput for clients on lossy cellular links — cellular RTT is high, so a too-small kernel buffer becomes the throughput ceiling).

**`999-` prefix is load-bearing**: Ubuntu's Azure cloud-image ships `/etc/sysctl.d/99-cloudimg-udp.conf` which pins `net.core.rmem_max = 1048576`. sysctl drop-ins are processed in **alphabetical** order with later files winning — `99-cloudimg-udp.conf` (`c` at index 3) sorts AFTER `99-bridge-quic.conf` (`b` at index 3), so a naive `99-` prefix gets clobbered. First attempt with `99-` looked correct in `sysctl --system` output (line `net.core.rmem_max = 7340032` printed) but the subsequent `99-cloudimg-udp.conf` line silently overrode it. **Verify with `sysctl net.core.rmem_max` AFTER `sysctl --system`** — NOT by trusting the apply-time output. Fix is a numerically-higher prefix (`999-`) or alphabetically-later filename. Re-applies idempotently across reboots via the `systemd-sysctl.service` unit. Bridge needs `systemctl restart 1-bit-bridge` to pick up the new ceiling (the UDP socket reads the cap once at `setsockopt(SO_RCVBUF)` time, then is fixed for that socket's lifetime). Burned 2026-05-24 during the post-deploy tuning pass.

**HTTP/3 packet pacing (`net.core.default_qdisc=fq`)** — recommended alongside the buffer cap above. quic-go paces sends in userspace, but a fair-queue kernel qdisc (`fq`) cooperates with that pacing and avoids bufferbloat-style latency spikes on egress — the configuration Google runs its own QUIC servers with. Add `net.core.default_qdisc=fq` to the same `/etc/sysctl.d/999-bridge-quic.conf` drop-in, `sudo sysctl --system`, then confirm with `sysctl net.core.default_qdisc` (same alphabetical-precedence caveat as the buffer keys — verify the live value, don't trust the apply-time output). Low-risk and reversible; measure the effect with the throughput telemetry below rather than assuming a win.

**Verifying UDP GSO is actually engaging** — quic-go uses UDP Generic Segmentation Offload (kernel ≥ 4.18) to hand the kernel batches larger than one MTU, cutting per-packet syscall overhead. To confirm it's active on a real kernel UDP socket: with a download in flight, run `sudo tcpdump -ni any 'udp port 443' -c 20 -v` and look for UDP payloads **larger than ~1500 bytes** leaving the host (the NIC/kernel segments downstream), or inspect `ss -uem`. The absence of quic-go's `failed to increase receive buffer size` line (after the buffer cap above) is the complementary signal that the socket got its headroom. **Caveat — tsnet-mode bridges only:** if a bridge ever runs Tailscale via embedded `tsnet` (neither current production bridge does — home-pc uses the host `tailscale.exe`, bridge.ars.md has Tailscale disabled), its HTTP/3 listener is a gVisor *userspace* socket that quic-go can't type-assert to `*net.UDPConn`, so GSO / `sendmmsg` / kernel pacing are silently disabled for that listener and the buffer cap helps only the outer WireGuard socket. Don't chase an "unoptimized" log line there — it's inherent to the userspace overlay, not a misconfiguration.

**Measuring the effect (data-driven tuning gate).** Since the download-telemetry change (PR #363), every large transfer (≥ 2 MiB — the `downloadThroughputMinBytes` floor) on `/v1/download` and `/v1/read` emits a `download_complete` structured log line carrying `proto`, `bytes_sent`, `duration_ms`, and `throughput_mbps`, and feeds the `bridge_http_download_throughput_mbps{proto}` Prometheus histogram (loopback `/metrics`). To compare before/after a tuning change: `journalctl -u 1-bit-bridge | grep download_complete` and bucket by `proto=h2` vs `proto=h3`. Apply one tuning change at a time, let real traffic flow, compare the distribution, keep or revert. Note the value is *effective delivery speed* (network ⊕ the iOS client's read pacing / disk I/O), so the h2-vs-h3 comparison is the trustworthy signal — not the absolute number.


### Demo bridge (`bridge.1-bit.app` — public read-only demo; ON bridge.ars.md since 2026-09-16)

Public read-only demo bridge behind the iOS app's **"Add demo bridge"** one-tap source (Sources → add menu). Exists for App Review and for users who want to see bridge features without running their own server. Stood up 2026-08-18 on its own Azure VM (UK South); **moved onto the bridge.ars.md host on 2026-09-16** as its own systemd unit + binary + user behind that host's HAProxy front door (the move is logged in the conductor repo's `ops/azure-migration.md`; the old VM is retired). Two properties define it and both are load-bearing:

- **`demo.enabled: true`** — playlist backup, favorites and playback-history uploads are structurally disabled (typed 404s; `/v1/health` drops their five feature flags and advertises `demoMode`), and demo clients leave no device rows. The bridge collects NOTHING from demo users; the iOS app locks its sync toggles off when it sees `demoMode`. **Never disable this in prod** — it is what makes the app's "collects nothing" claim true.
- **`demo.tokenSHA256`** — the static bearer token every installed iOS app carries (`DemoBridgeConfiguration` in the iOS repo). The hash lives in bridge.yaml; the raw token lives only in the app + the iOS repo. **Never change or remove it** — a changed hash 401s every shipped app until its next App Store release. It survives a `tokens.json` / dataDir wipe by construction (config-seeded, in-memory).

**Coordinates** (everything else about the host — NSG, ufw, HAProxy, ZFS — is the bridge.ars.md section above and the conductor repo's `ops/hosts.md`):

| Item | Value |
|---|---|
| Host / SSH | the bridge.ars.md VM: `ssh -i <VPS-SSH-KEY> <VPS-SSH>` (Azure NSG source-allowlists :22 — see the SSH-flap note above; multiplex over one connection) |
| Service manager | systemd `1-bit-bridge-demo.service` — `User=onebit-demo` (nologin system user), the tenant template's hardening (`ProtectSystem=strict`, `ProtectHome=yes`, empty capability set, `MemoryMax=2G`) |
| Binary | `/usr/local/bin/bridge-demo` — the release artifact (see below). Separate from `/usr/local/bin/bridge` and unit `1-bit-bridge`, the previous operator install still on this host. The operator bridge is the NUC since 2026-09-22. A deploy of one never restarts the other |
| Config | `/srv/onebit-demo/bridge.yaml` (owner `onebit-demo`, 0600 — `sudo cat` to read) |
| Data dir | `/srv/onebit-demo/data/` (adminauth.json, server.crt/.key, acme/, backups/, transcoded/, waveforms/, bridge.db, atlas-harvest.json) |
| Library | `/srv/onebit-demo/library/` — GENERATED demo content only (see `tools/demo-library/`); never put real/licensed music here |
| Storage | ZFS dataset `tank/public-demo` (quota 24 G, lz4) mounted at `/srv/onebit-demo` — the SAME path the old VM used, so nothing below this table changed |
| Log | `journalctl -u 1-bit-bridge-demo` |
| Public endpoint | `https://bridge.1-bit.app/` → HAProxy `:443` SNI passthrough (`use_backend demo_bridge if { req.ssl_sni -i bridge.1-bit.app }` in `1-bit-conductor/host/haproxy/haproxy.cfg`, pinned by `TestTenantsStayPassthroughOn443`) → the bridge on loopback `127.0.0.1:8446`. The bridge terminates its OWN TLS (autocert, TLS-ALPN-01 rides the passthrough), so the certificate the shipped apps see is the bridge's, never the proxy's |
| Admin console | `https://127.0.0.1:7791/` — **loopback-bound, reach via SSH tunnel only** (`ssh -L 7791:127.0.0.1:7791 -i <VPS-SSH-KEY> <VPS-SSH>`, then open `https://127.0.0.1:7791/`). **The local port must equal the admin port** (here 7791 on both ends); a different local port makes every console mutation 403 with JSON `error: cross_origin`. This bridge runs in public mode, so the message is the short one; only in loopback mode does it also name the admin port with an equal-port `ssh -L` example. Credentials in `/srv/onebit-demo/ADMIN_CREDENTIALS.txt` (`sudo cat`) |
| Bridge CLIs | **always as the service user**: `sudo -u onebit-demo /usr/local/bin/bridge-demo <cmd> -config /srv/onebit-demo/bridge.yaml …` — a root- or `arsenie`-run CLI leaves root-owned files under `data/` and the service's sweepers then fail every job (observed 2026-08-18 on the old VM); heal with `sudo chown -R onebit-demo:onebit-demo /srv/onebit-demo && sudo systemctl restart 1-bit-bridge-demo`. A root-run `bridge pair` / `bridge token` does it to `tokens.json`: the bridge then checks devices against the tokens it last read (the device just paired is refused, one just revoked still accepted) and says so ONCE in the journal, `token store unreadable; checking devices against the tokens last read … uid=… hint=…`; the first request after the chown reads the file again, `token store readable again … tokens=N`, no restart needed for that file (from #1047; before it, the only trace was an ERROR per request from a device it already knew). **From v0.2.1 a root run keeps the owner of the files it REPLACES** — `tokens.json`, `adminauth.json` and its tickets, `bridge.yaml`, the TLS pair, `update-state.json` (`fsutil.KeepOwner`, #1048) — so `sudo bridge pair`, `sudo bridge admin reset-password`, `sudo bridge cert rotate` and `sudo bridge update` no longer break the service. **From the release that carries #1087, a root run of the job and database CLIs** (`scan`, `upscale` / `optimize` / `render` / `analyze`, `artwork`, `backup` / `restore`, `manifest`, `library`, `variants move`) **gives every directory and file it creates the install's owner too** (a new entry takes the owner of the directory it is created in; the render scratch in a shared temp dir and a `variants move --to` directory take the variants directory's), so `sudo` is safe for those as well. The rule above still stands for a run as ANOTHER non-root user (it cannot give files away), for `bridge tsnet auth`, and for a CLI on an older bridge: the job and database CLIs before that release, every CLI before v0.2.1 |

**Network posture** is the host's, not the demo's: the VM's NSG (`1bitbridge-nsg`) opens 443/tcp to the internet and source-allowlists 22 and 7790; ufw allows everything it lists from anywhere and is not the gate (verified 2026-09-18). Nothing listens off-loopback for the demo itself. HTTP/3 does NOT reach it (HAProxy is a TCP passthrough; the old VM's 443/udp is gone) — same as bridge.ars.md, and the iOS client falls back to h2 by itself.

**systemd unit** (`/etc/systemd/system/1-bit-bridge-demo.service`; `Restart=always` because the console's Restart button exits 0):

```ini
[Unit]
Description=1-bit-bridge PUBLIC DEMO (bridge.1-bit.app)
After=network-online.target zfs-mount.service zfs.target haproxy.service
Wants=network-online.target
ConditionPathIsMountPoint=/srv/onebit-demo
ConditionPathExists=/srv/onebit-demo/bridge.yaml

[Service]
Type=simple
User=onebit-demo
Group=onebit-demo
WorkingDirectory=/srv/onebit-demo
ExecStart=/usr/local/bin/bridge-demo serve --config /srv/onebit-demo/bridge.yaml
Restart=always
RestartSec=3
KillSignal=SIGTERM
KillMode=mixed
TimeoutStopSec=45
CPUWeight=100
MemoryHigh=1024M
MemoryMax=2G
TasksMax=1024
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
ReadWritePaths=/srv/onebit-demo
PrivateTmp=yes
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
RestrictSUIDSGID=yes
RestrictRealtime=yes
LockPersonality=yes
UMask=0027
ProtectProc=invisible
ProtectHostname=yes
ProtectClock=yes
RemoveIPC=yes
CapabilityBoundingSet=

[Install]
WantedBy=multi-user.target
```

No `CAP_NET_BIND_SERVICE`: both listeners are loopback high ports; HAProxy owns :443.

**Config shape** (`/srv/onebit-demo/bridge.yaml`): public mode + autocert for `bridge.1-bit.app` (email `ars@ars.md`) with **`autocert.external443Mapping: true`** (the listener is `127.0.0.1:8446`, the world reaches it on :443 through the passthrough — without the flag public-mode validation refuses autocert off :443), `adminAddress: 127.0.0.1:7791`, `libraryName: "1-bit Demo Library"`, `analysis.enabled: true` (waveforms / loudness / DR / spectrum / key+tempo are half the demo), and the `demo:` block with `enabled: true` + the pinned `tokenSHA256` (`798007f038402931d0d34cd15284d864fb6fdb728a23740af61674d369b66506`). Host audio toolchain (`sox libsox-fmt-all ffmpeg`) is the host's. The pre-move config is kept beside it as `bridge.yaml.uksouth-20260916`.

**Known interim on the v0.1.9 artifact — one unreachable alternate endpoint.** `/v1/health.endpoints` reads `["https://bridge.1-bit.app", "https://bridge.1-bit.app:8446"]`: the tag's `publicModeEndpoints` appends `https://<autocert.domain>:<listen port>` whenever the listen port is not 443, and `:8446` is loopback-only here. PR #871 (`fix(api): don't advertise a listen port a proxy has remapped`, 2026-09-08) fixed exactly this on `main`, after the tag. Cost until the next release artifact: iOS puts the alternate into its failover rotation, which it consults only after the primary FAILS — so normal operation is unaffected and a demo outage merely reads as offline more slowly. A loopback `:443` listener would collapse the pair on the tag, and it is not available: HAProxy's wildcard `:::443` conflicts with any loopback `:443` bind on Linux (measured `EADDRINUSE`, 2026-09-16). **After the first release-artifact deploy that includes #871, verify `endpoints` reads exactly `["https://bridge.1-bit.app"]`** and delete this paragraph.

**Update per release.** There is one release procedure: the published artifact.
The iOS repo's release checklist points here. `.env.demo` (untracked) carries
`HOST=<VPS-SSH>`, the VPS key, `REMOTE_BIN=/usr/local/bin/bridge-demo`,
`SVC=1-bit-bridge-demo` and `HEALTH_URL=https://bridge.1-bit.app/v1/health`.
The swap uses the `REMOTE_BIN` and `SVC` overrides. The script's defaults (`SVC=1-bit-bridge`,
`REMOTE_BIN=/usr/local/bin/bridge`) name the previous operator unit and binary
still on this host. A demo swap must not touch them or restart that unit. The
operator bridge moved to the NUC on 2026-09-22.

The artifact is what `latestServerVersion` names. It carries goreleaser's clean
`{{.Version}}` stamp (`0.1.9`, no `v`), so `serverVersion` matches the tag exactly.

```sh
# 1. Fetch + verify against the release's OWN manifest, then extract.
gh release download v0.1.9 -R acoseac/1-bit-bridge \
  -p '1-bit-bridge_0.1.9_linux_amd64.tar.gz' -p 'checksums.txt' -D /tmp/rel
(cd /tmp/rel && shasum -a 256 -c checksums.txt --ignore-missing && tar xzf *_linux_amd64.tar.gz)

# 2. Upload THAT binary -- /tmp/rel/bridge, NOT dist/bridge-linux-amd64. The
#    bridge.ars.md upload step above hardcodes the locally-built path, so
#    "then follow the flow above" would ship a main build.
scp -i <VPS-SSH-KEY> /tmp/rel/bridge <VPS-SSH>:/tmp/bridge.new
shasum -a 256 /tmp/rel/bridge                                          # local
ssh -i <VPS-SSH-KEY> <VPS-SSH> 'chmod +x /tmp/bridge.new
                                  sha256sum /tmp/bridge.new
                                  /tmp/bridge.new version'             # remote

# Gate on BOTH: the digests match, AND `version` prints a bare `0.1.9` with no
# -N-g<sha> suffix. The second is the one that catches having uploaded the
# wrong file, which a digest comparison against that same wrong file cannot.

# 3. Then the DETACHED swap -> setcap -> restart from the bridge.ars.md section,
#    with REMOTE_BIN=/usr/local/bin/bridge-demo and SVC=1-bit-bridge-demo -- it
#    operates on /tmp/bridge.new and never names the local path. `.env.demo`
#    carries both. NEVER let a demo swap touch /usr/local/bin/bridge or restart
#    unit 1-bit-bridge. Those are the previous operator install, still on this
#    host; the operator bridge is the NUC since 2026-09-22. The script's
#    defaults name them, which is why SVC and REMOTE_BIN are set here.
```

Keep the detached dispatch: the window between the two `mv`s is the one state with no
binary at `/usr/local/bin/bridge-demo`. Confirm with `serverVersion` reading exactly the
tag afterwards (`0.1.9`, with no `-N-g<sha>` suffix): that is the signal the version
string is clean, and `/v1/health` gives it to any caller.

This host is the only one where the version string is user-visible. A build of
`main` is whatever `git describe --tags` yields; one commit past a tag that is
`v0.1.9-1-g8f3a873`. Since #797 (2026-08-30) the updater reads the describe suffix as
build metadata (`normalizeDescribe` in `internal/updater/updater.go`), so that build
compares EQUAL to its tag and is offered no update, while a real release still lands:

```
semverGreater("0.1.9",  "0.1.9-1-g8f3a873") == false    # 0.1.9+1.g8f3a873 == 0.1.9
semverGreater("0.1.10", "0.1.9-1-g8f3a873") == true     # the next release
```

So `updateAvailable` cannot tell a hotfix from an artifact deploy: both read `false`
until the next release. `/v1/health` also withholds it from an unauthenticated caller
(it reads `null`), which is why the probes below check `serverVersion` instead.

Before #797 a describe string was a semver prerelease, ranked BELOW the plain release,
and iOS is not passive about that: `BridgeEditorView.probeResultSection` renders
`bridgeUpdateAdvisoryRow` with **no demo gate**, so a user opening the demo bridge in
Settings was told *"Bridge update available · 0.1.9"* about a server they do not own.
(Observed 2026-08-26; the host had been shipping that since 08-20, on a build whose only
delta from the tag was a docs commit.) #797 fixed it, and the other two bridges, which
track `main` deliberately, no longer report an update between releases either.

**A build of the deploy script from `main` is only a hotfix with no tag.** It
must still name the demo unit, or the script's defaults restart the previous
operator install:

```sh
ENV_FILE=deploy/linux/.env.demo ./deploy/linux/deploy-bridge-vps.sh
```

That binary's `serverVersion` is the describe string, which demo users see until
the next tagged artifact. Check afterwards the same way: an artifact deploy reads
exactly the tag, a hotfix reads `<tag>-N-g<sha>`:

```sh
curl -s https://bridge.1-bit.app/v1/health | jq '.serverVersion, .leCertNotAfter, .endpoints, (.features | index("demoMode") != null)'
# Expect: the new version (exactly the tag after an artifact deploy; a main-built
# hotfix reads <tag>-N-g<sha>), an LE expiry ~90d out, the single endpoint once
# #871 has shipped, and `true` (demoMode advertised). Not `updateAvailable`:
# /v1/health withholds it from an unauthenticated caller, and since #797 it
# reads `false` for a hotfix too.
```

**Demo content** is openly licensed recordings only, since 2026-11-06 (the owner: no AI-generated music): Kimiko Ishizaka (Open Goldberg Variations, Well-Tempered Clavier Book 1, The Art of the Fugue; CC0), Musopen's Complete Chopin Collection, Studio Accantus's Kolędy polskie (CC BY 3.0: credit per track, in its tags), and Musikverket's chorales and Christmas songs. `PROVENANCE-2026-11.md` beside the library records each new file's source, licence and audio MD5; a new recording joins it, with its licence checked on its own page first. A recording is clear worldwide only if first published by 1925 or expressly licensed. `tools/demo-library/` generated the earlier invented artists and no longer feeds this library; they were moved out to `removed-ai-20261106/` beside it. To change the library: prepare the tree on the workstation, then

```sh
rsync -av --delete --rsync-path="sudo -u onebit-demo rsync" <out>/library/ <VPS-SSH>:/srv/onebit-demo/library/
```

(the tree is owned by the service user, so a plain rsync as `arsenie` cannot write it — the remote side runs AS `onebit-demo`, which lands every file with the right owner and needs no chown pass) and trigger a **Full rescan** (admin console via tunnel, or `sudo systemctl restart 1-bit-bridge-demo` — startup scans). Remember the standing doctrine: delta scans never delete, so removals need the full rescan, and a removed row goes only after three scans miss it (2026-11-06: three restarts, 150 s apart).

**The Christmas mix on the demo** (B750; from the release that carries it, 0.2.4 by plan). The demo has no history, hearts or uploads, so most smart mixes never appear there, and in December this one is what it shows: `GET /v1/smart-playlists` serves it from 1 December to 5 January (UTC) and leaves it out otherwise, while the console lists it all year, marked out of season. It is chosen by tags alone, so the library's tags are what it needs: each Christmas track carries `GENRE=Christmas` (one value of a multi-valued genre is enough; `Kolędy`, `Jul` and the other genres in `internal/smartplaylist/christmas.go` count too), or an album title holding a Christmas word (`Christmas`, `Kolędy`, `Julsånger`, `Weihnachten`…), or a carol's own title; the ARTIST tag never qualifies a track. The mix needs at least 15 such tracks from at least 3 albums or 3 artists, the artist being each track's ARTIST tag (the performer: `Various Artists` is one artist), and holds at most 100, at most 8 by one performer ahead of the rest, in an order kept for the whole season. With the three Christmas albums tagged `GENRE=Christmas` it holds every track of the three, and on a bridge with no history it is the first shelf, so the app's hero, in December. After a retag, a full rescan and then a regeneration (the run 120 s after a restart, or the console's "Regenerate all") rebuild it; nothing else needs doing on 1 December or 6 January.

**Upscaling + CarPlay-optimized variants on the demo bridge** are deliberately allowed (they showcase the features against the hosted lossless content): `upscale.enabled: true` + `autoOptimize` in the demo config. This is safe ONLY because demo mode 403s the four upscale MUTATION endpoints (`demo_read_only` — `POST /v1/upscale`, `POST /v1/upscale/batch`, `DELETE /v1/upscale/batches/{id}`, `DELETE /v1/upscale/variants`): every bearer on this host is effectively public, and an open batch endpoint would let anyone burn its CPU. The operator generates variants via the loopback admin console's Browse views (SSH tunnel), which don't route through those handlers. The `bridge upscale` / `bridge optimize` CLIs work too — **as the service user** (the coordinates table's CLI row); a root-run CLI creates `data/transcoded/` subdirs and DB/WAL siblings owned by root, and the service's auto-optimize sweeper then fails every job with `mkdir … permission denied` (observed 2026-08-18 — the sweep burned a whole pass silently). From the release that carries #1087 a root run gives what it creates the install's owner (the coordinates table's CLI row). The "DB/WAL siblings" half did not reproduce when measured on 2026-09-28: SQLite gives its `-wal` and `-shm` the database file's owner itself when root opens a store the service owns, and only a database root CREATES was root's.

**Atlas enrichment on the demo bridge:** `enrich.musicbrainzBaseURL` / `coverArtBaseURL` point at `https://atlas.ars.md` (keyless server-to-server, mirrors bridge.ars.md — kills public-MusicBrainz 503s); since the move Atlas is on the same host, so that name resolves to loopback via `/etc/hosts` and the requests never leave the box. Rich-tier bios (`atlas.enabled: true` + `harvestEnabled: true`) are safe here ONLY because demo mode 403s `POST /v1/atlas-ingest` (`demo_read_only`) — the client-content push a public bearer could poison; the bridge instead pulls bios itself via the harvest client, bootstrapped ONCE by the operator's attested 1-bit app (on the demo share in the app: set Atlas base URL `https://atlas.ars.md` + enable the harvest toggle; App Attest needs a real device, not the Simulator). Harvest state persists in `data/atlas-harvest.json` (carried over in the move); re-provision only when new content needs harvesting after the token TTL.

**Do-nots:** never wipe `/srv/onebit-demo/data/acme/` (LE duplicate-cert rate limit — the cache moved with the data, so the move cost no issuance); never rotate `demo.tokenSHA256` outside an iOS release cycle; never flip `demo.enabled` off; never bind the admin console off-loopback here (nobody but the operator ever needs it); never point a demo deploy at `/usr/local/bin/bridge` or `1-bit-bridge` (the previous operator install still on this host, and the script's defaults; the operator bridge is the NUC since 2026-09-22).

## Post-merge deployment

After **any** main-branch merge that ships a runtime fix, regenerate the local test fixture AND the Windows production host's binary. The PR workflow above ends at "merge"; this section is what runs next so the visible bridges actually pick up the change. Skip this for docs-only / CLAUDE.md-only / test-only merges where no shipped binary changes behavior.

### Step 1 — local test fixture (`/tmp/bridge-live/`)

```sh
git checkout main && git pull --ff-only
make build
kill -TERM $(pgrep -f "bin/bridge serve --config /tmp/bridge-live")   # graceful — wait for STOPPED
nohup ./bin/bridge serve --config /tmp/bridge-live/bridge.yaml >> /tmp/bridge-live/serve.log 2>&1 &
disown
curl -sk https://127.0.0.1:7788/v1/health   # confirm new serverVersion
```

Health-check tail: `tail -25 /tmp/bridge-live/serve.log` — look for the single-`v` banner and (on tsnet-mode bridges) the `tsnet HTTP/3 listeners bound count=N ipsReported=N port=...` INFO line.

### Step 2 — Windows production bridge (`home-pc`)

Full coordinates + canonical update procedure live in the `home-pc (Windows)` subsection under "Production deployments" above — don't duplicate the deploy commands here; consult that section directly. The host now runs the scheduled-task setup (binary at `C:\1-bit-bridge\bin\bridge.exe`, scheduled task `1-bit-bridge (home-pc)`); the older service-based flow with the desktop-resident exe is deprecated.

**One-line summary**: `scp` any changed helper scripts → `pwsh ... setup-bridge-windows.ps1` (pulls `main`, runs `go build` in-place on the Windows host, adds to the YAML only what is missing) → `pwsh ... task-bridge-windows.ps1` (re-registers + starts the scheduled task) → `curl -sk https://<host>:7788/v1/health` to confirm `serverVersion`.

**What's safe to skip across upgrades:**
- TLS cert / fingerprint — unchanged on an update, so paired iOS clients don't need re-pairing. **This is only true because `setup-bridge-windows.ps1` skips `bridge init` when a config already exists** (fixed 2026-06-01). To deliberately re-mint the cert (then every device must re-pair), run `rotate-cert-windows.ps1` — never `init -force`. If you ever see "config exists -- re-running init with -force" in the setup output, you're on the OLD script and it's about to break every pairing; abort and re-pull the fixed script.
- Config file — `setup-bridge-windows.ps1` only adds `customEndpoints` + `upscale.variantsDir` where they are missing, and on an existing install the folder only while `BRIDGE_VARIANTS` is set; existing config preserved. Until 2026-12-27 it wrote its own folder over a saved one. To go back to the default folder in the console, unset `BRIDGE_VARIANTS` too, or the next run saves the folder it names.
- Library DB — schema migrations are append-only and idempotent; the same DB carries forward across releases.

### Step 3 — operator bridge (home NUC since 2026-09-22)

The operator bridge is the NUC (`<OPERATOR-SSH>`), not `bridge.ars.md`. Drive the manual form in the `bridge.ars.md` subsection by hand (the deploy script cannot verify a self-signed host; every health probe needs `curl -k`). Paths, the unit name and the health URL come from `ops/coordinates.local.md`. The commands below are the previous public-mode layout on `bridge.ars.md` (`/usr/local/bin/bridge`, unit `1-bit-bridge`). That host now runs only the public demo, whose release deploy is Step 4.

**One-line summary** (previous layout on bridge.ars.md, not the NUC): `GOOS=linux GOARCH=amd64 go build … -o dist/bridge-linux-amd64 ./cmd/bridge` → `scp -i ~/.ssh/<VPS-SSH-KEY> … :/tmp/bridge.new` → SHA-256 verify → two-step `sudo mv` swap + `setcap cap_net_bind_service=+ep` + `systemctl restart 1-bit-bridge`.

**Public-mode-specific verification** (extends the `/v1/health` check):

```sh
curl -s https://bridge.ars.md/v1/health | jq '.serverVersion, .certNotAfter, .leCertNotAfter'
# Previous public-mode layout on this VPS. The operator bridge is the NUC
# since 2026-09-22 (probe it with curl -k). https://bridge.ars.md no longer
# answers as a bridge.
# Expect, while this layout was live: ServerVersion string matches the build,
# certNotAfter ~397d out (self-signed pinned cert), leCertNotAfter ~90d out
# (Let's Encrypt).
```

**Connection-issues hint** (re-stated for the post-merge loop): SSH and the admin port `7790` are allowlisted to the operator's ranges (the Azure NSG since 2026-09-16; ufw before). A residential CGNAT rotation or VPN flip can make those fail while `/v1/health` over :443 still works — that's a whitelist class of issue, NOT a bridge bug. Add the new source range to the NSG rules — ufw allows those ports from anywhere and is not the gate.

### Step 4 — demo bridge (`bridge.1-bit.app`)

Public read-only demo bridge (the iOS "Add demo bridge" target). Full coordinates + rationale live in the `Demo bridge` subsection under "Production deployments" above.

**One-line summary**: deploy the release artifact (the Demo bridge section), with `SVC=1-bit-bridge-demo` and `REMOTE_BIN=/usr/local/bin/bridge-demo`. A `git describe` build of `main` is only a hotfix with no tag, and its `serverVersion`, the describe string, is what demo users see until the next tagged artifact. Then `curl -s https://bridge.1-bit.app/v1/health | jq '.serverVersion, (.features | index("demoMode") != null)'` — expect exactly the tag after an artifact deploy, and `true`. If `demoMode` ever reads `false` on this host, STOP and fix the config before anything else: the read-only posture is what the iOS app's "collects nothing" demo claim rests on.

**SSH-flap note (2026-08-17): it is not the key, and it is not necessarily all-or-nothing.**

- **Tell the classes apart by WHERE it fails.** `Operation timed out` on `:22` is a TCP-connect failure — it happens before any key is offered, so *no key can fix it*. A wrong key gives `Permission denied (publickey)` over an established connection instead. Confirm by probing ports: `:443` answering while `:22` is filtered on the same resolved IP is the allowlist.
- **It can flap within seconds, and per-port.** Back-to-back probes gave timeout, then open, then twelve consecutive failures — while `:7789` stayed reachable throughout from the same workstation. So a single failed `ssh` proves nothing; probe twice before concluding anything, and re-run the deploy script (it is idempotent, and the SHA gate means a partial upload can never replace a working binary).
- **A LAN host with its own allowlisted egress works as a pure TCP relay:** `ssh -J <RELAY-SSH> -i ~/.ssh/<VPS-SSH-KEY> <VPS-SSH>`. `-J` tunnels only TCP, so the key never leaves the workstation and no binary transits the relay — strictly better than copying either. To make the deploy script take that route, set **`SSH_OPTS="-J <RELAY-SSH>"`** (in `deploy/linux/.env` or inline). **Not `HOST`** — `HOST` is passed as ssh's target argument, so a ProxyJump form there cannot work; an earlier revision of this note said otherwise. An option whose *value* contains spaces (a full `ProxyCommand`) needs `~/.ssh/config` instead, since `SSH_OPTS` is word-split.
- **Verification never needs SSH.** `/v1/health` on `:443` is open to everyone, so poll `serverVersion` there to confirm a deploy landed — which is what the script now does.


## Release deploy ledger

One row per deploy that changed the config surface or carries checks that must
be run afterwards. **Read the row before deploying**: the "config keys" column
is the rollback hazard (the loader is strict — an older binary meeting a newer
key crash-loops; see the rollback note under bridge.ars.md), and the "after"
column is the list of things a deploy is not finished until someone has looked
at. A check that only lives in a to-do note on one machine is a check nobody
runs; that is how the #849–#851 verification sat unrun for four days on a
bridge that already had the fix.

| Version | Date | Hosts | Config keys added since the previous row | After the restart |
|---|---|---|---|---|
| `v0.1.9-154` | 2026-09-08 | bridge.ars.md | `upscale.dsdRender.*`, `upscale.tempDir` (#863) | `bridge doctor` → `dsd-render-toolchain` ok; `/v1/health` advertises `dsdRender`; `upscale.tempDir` set explicitly (PrivateTmp) |
| `v0.2.0` | 2026-09-18 | bridge.ars.md (operator) → the three hosted tenants → demo, all from the RELEASE ARTIFACT (`1-bit-bridge_0.2.0_linux_amd64.tar.gz`, checksum-verified); **home-pc not deployed** | `atlas.lyricsEnabled` (#887), `deployment.managedControls` (#876). Both `omitempty`, both default off; neither was written on any host, so the one-step binary rollback applies: `bridge.old-20260918-114618`, `bridge-demo.old-20260918-114647`, tenants `releases/v0.1.9-216-g393a47e` (flip `current`, restart `bridge@*`). | Items 1 and 7 done on the day: all five endpoints `0.2.0` with `lyrics`, `dsdRender` on bridge.ars.md only, `dlnaArtwork` absent, `demoMode` true on the demo, `bridge doctor` exit 0 on the live config. Item 2: NO re-extraction — every deployed host was on `-216`, which already carried `ExtractorVersion` 10 (8 → 10 landed with `-207`), and every row on all five live DBs is stamped 10 (measured 12:58Z), so no version-stale re-extraction was required — which is all the histogram proves; see item 2. Items 3–5 OPEN (the steady-state checks, per unit; 4's wall-clock is the #850 detector, 3's grep only counts extraction errors). Item 6 is the next nightly fuzz run; item 8 DONE (the note is marked). |
| `v0.2.0-39-gdc2e171` | 2026-09-22 | **`<OPERATOR-SSH>` (the NUC) ONLY** — first deploy to the host that replaced `bridge.ars.md`. Demo, tenants and home-pc NOT deployed; they remain on `v0.2.0`. | **NONE.** The window added one config field (`integrity.variantSweepMaxDeletePercent`, #940) but it is `omitempty` with a default and was not written here, so the one-step binary rollback applies: `sudo mv /usr/local/bin/bridge.old-20260922-144244 /usr/local/bin/bridge && sudo setcap cap_net_bind_service=+ep /usr/local/bin/bridge && sudo systemctl restart 1-bit-bridge` — the `setcap` is not optional, the swap drops the file capability and this unit binds `:443` as an unprivileged user. | Carries #934–#966: the post-v0.2.0 window plus its review. **`ExtractorVersion` 10 → 13**, so the startup scan re-extracted all 21,460 tracks — **completed in under 2 minutes** on the local USB SSD, against the hours a B2-mounted host needs. Verified on the day: health `v0.2.0-39-gdc2e171`, **cert fingerprint UNCHANGED** (`AB:1B:79:…:76:3E` — iOS pins survive, no re-pairing), `bridge doctor` 14 ok / 2 warn / 0 fail on the live config (both warns benign: the `:443` bind probe cannot elevate, and no browser opener on a headless box), `variants-index` 10248 rows / 10248 files all referenced, `sidecar-paths` clean, 0 restarts. **#947's debounce fired on its first run and found 29 genuinely truncated FLACs** (`tracksUnreadable: 29`, threshold 3, suppressed 0 — they are on strike one); they are listed by `GET /api/analysis/unreadable`, by the Jobs page and now by `bridge status`, and they are files to REPLACE, not a bridge fault. Re-check that they reach `suppressed: 29` rather than being retried forever. |
| `v0.2.0-58-gaca8be3` | 2026-09-23 | **`<OPERATOR-SSH>` (the NUC) ONLY.** Demo, tenants and home-pc NOT deployed; they remain on `v0.2.0`. | **NONE.** No config key and no migration in the window — verified by diffing `internal/config/` and `internal/manifest/` across `dc2e171..main`, not assumed. One-step binary rollback: `sudo mv /usr/local/bin/bridge.old-20260923-065952 /usr/local/bin/bridge && sudo setcap cap_net_bind_service=+ep /usr/local/bin/bridge && sudo systemctl restart 1-bit-bridge` — the `setcap` is not optional. | Carries #967–#975 plus ten dependency bumps (`modernc.org/sqlite` 1.56.0 → 1.59.0 is the notable one; it moves the embedded engine 3.53.3 → 3.53.4, and the v46 partial-index plan assertion still passes on it). **`ExtractorVersion` 13 → 14**, so the startup scan re-extracted all 21,460 tracks — **completed in ~70 s**, consistent with the previous row. Verified on the day: health `v0.2.0-58-gaca8be3`, **cert fingerprint UNCHANGED** (`AB:1B:79:…:76:3E`), track count unchanged at 21,460, `bridge doctor` **15 ok / 1 warn / 0 fail** exit 0 (one better than the previous row — `port-api` / `port-admin` now grade the capability-bound binary as ok rather than warning, #970), `variants-index` 10248 rows / 10248 files all referenced, `sidecar-paths` clean, 0 restarts. Only ERROR lines were three transient MusicBrainz 503s on one album, which the enricher is required NOT to cache. **The previous row's open item is CLOSED: the truncated FLACs reached `suppressed: 30` of 30** (threshold 3), so #947's debounce is doing what it exists to do — they are still files to REPLACE. ⚠️ **`/tmp` on this host is a tmpfs** (31 GB, RAM-backed) — the opposite of `bridge.ars.md`, whose note says to verify this per host. `upscale.tempDir` is explicitly `/home/arsenie/bridge-data/tmp` (on disk), so the multi-GB DSD render scratch cannot pressure RAM; do not clear that setting here. |
| `v0.2.0-210-g889522c1` | 2026-10-01 | **`<OPERATOR-SSH>` (the NUC) ONLY**: the v0.2.1 release candidate (`889522c1`), cross-compiled locally with go1.26.6 and `make build-all`'s ldflags. Demo, tenants and home-pc NOT deployed in this row; the tenants took `v0.2.0-211` the same day (the next row). | **NONE.** No config key in `aca8be3..889522c1` (the one key since v0.2.0, `integrity.variantSweepMaxDeletePercent`, is older and not written here), and `bridge.yaml` is byte-identical before and after. Migrations **v47 to v50** ran; an older binary skips them, so the one-step binary rollback applies: `sudo mv /usr/local/bin/bridge /usr/local/bin/bridge.broken && sudo mv /usr/local/bin/bridge.old-20261001-015038 /usr/local/bin/bridge && sudo setcap cap_net_bind_service=+ep /usr/local/bin/bridge && sudo systemctl restart 1-bit-bridge`. Pre-deploy database snapshot: `data/backups/2026-09-30T23-50-32Z` (`bridge backup --keep 0`, run by the old binary). | **`ExtractorVersion` 14 to 21**: the startup scan re-read all 21,550 tracks in 54 s. **19 took the full upsert leg** (15 DSF tracks gaining ReplayGain from their `TXXX` frames, B116; 4 SACD virtual rows, which every bump re-upserts) and were re-enriched at once (enrichment pending 0); the other 21,531 were stamped, 229 of them through B188's settle (0 rewritten). The only WARNs were 26 `flac format parse failed` (`read magic: EOF`), the library's 26 zero-byte FLACs read once on the version-stale leg; 0 ERROR, 0 restarts. Cert fingerprint unchanged; `bridge doctor` exit 0 (`browser-opener` warn only). **DSD renditions move to `v2`**: the first auto-optimize sweep, 3 min after boot, queued 200 of 1,957, and all 200 rendered in 13 min with 0 failures (+5.26 GB). **1,757 remain, 200 per sweep every 6 h, about nine sweeps**: check that the auto-optimize card's `remaining` reaches 0 and watch the variants volume's free space. The `v1` files stay beside them. |
| `v0.2.0-211-gf2bb02bd` | 2026-10-01, about 05:10Z | **All 19 hosted tenants**, upgraded by the control plane from `v0.2.0`. The demo stays on `v0.2.0`; home-pc NOT deployed. | **NONE** over the previous row: `f2bb02bd` is #1132 (README and this runbook only). Against the tenants' `v0.2.0`, the one key is `integrity.variantSweepMaxDeletePercent` (#940, `omitempty`, with a default). | Recorded from the operator's report after the deploy; the tenant upgrade's checks are the control plane's record, not this runbook's. |
| `0.2.1` | 2026-10-01 08:18:31Z | **`<OPERATOR-SSH>` (the NUC)**, from the RELEASE ARTIFACT (`1-bit-bridge_0.2.1_linux_amd64.tar.gz`, checksum-verified; the `bridge` inside it sha256 `d75d3d29…ddd441`), over the candidate `v0.2.0-210-g889522c1`. | **NONE.** `889522c1..bd4f93a6` adds no config key and no migration (production code: `internal/manifest/extractors.go` and `internal/dlna/discovery/url_policy.go` only), so the one-step binary rollback applies: `sudo mv /usr/local/bin/bridge /usr/local/bin/bridge.broken && sudo mv /usr/local/bin/bridge.old-20261001-081831-rc /usr/local/bin/bridge && sudo setcap cap_net_bind_service=+ep /usr/local/bin/bridge && sudo systemctl restart 1-bit-bridge`. | **`ExtractorVersion` 21 to 22** (`bd4f93a6`): the startup scan re-reads every track once, and only a Vorbis row whose year was stored as 1 changes. Recorded from the deploy session's report: healthy. |
| `0.2.1` | 2026-10-01 08:48:12Z | **The public demo** (`1-bit-bridge-demo` on bridge.ars.md), the same artifact, over `0.2.0`. | Against the demo's `0.2.0`, the one key is `integrity.variantSweepMaxDeletePercent` (#940, `omitempty`, with a default, not written), and migrations v45 to v50 ran, which `0.2.0` skips, so the one-step binary rollback applies: `bridge-demo.old-20261001-084812` (the `0.2.0` artifact), through `.env.demo` (`SVC=1-bit-bridge-demo`, `REMOTE_BIN=/usr/local/bin/bridge-demo`). | **`ExtractorVersion` 10 to 22**: the startup scan re-reads every track once. Recorded from the deploy session's report: healthy. |
| `0.2.1` | 2026-10-01 09:10:10–09:12:17Z | **All 19 hosted tenants**, the same artifact installed as `releases/0.2.1`, over the candidate `v0.2.0-211-gf2bb02bd`. home-pc NOT deployed. | **NONE** (as for the NUC). Rollback: tenants `releases/v0.2.0-211-gf2bb02bd` (flip `current`, restart the active `bridge@*`). | Each tenant healthy in 1.1 s; `/v1/health` `0.2.1` on :443 and :8443 through HAProxy with the certificate verified, every console `302` to `/login`. 0 ERROR; the only WARN is one `cert SANs are stale` per start, the known false positive on the wildcard (never rotate a tenant's certificate). The re-read stamped all 1,688 tenant tracks at 22 and changed none: no tenant held a year-1 row. Watched to +30 min: no restart, no tenant off target, the dashboard 19 up with `disagreements=0`, the journals unchanged. The control plane's record has the rest. |
| `v0.2.1-38-gfeaf82f9` | 2026-10-11 18:23:01Z | **`<OPERATOR-SSH>` (the NUC) ONLY**: `main` at `feaf82f9` (B319, the DLNA listener's stereo DSD silence), cross-compiled locally with go1.26.6 (`GOTOOLCHAIN=go1.26.6 CGO_ENABLED=0`) and `make build-all`'s ldflags, sha256 `3c2738ef…dcf5b54`, over `0.2.1`. Demo, tenants and home-pc NOT deployed; they remain on `0.2.1`. | **NONE.** `v0.2.1..feaf82f9` changes only comments in `internal/config/config.go`, and `bridge.yaml` was not touched. Migrations **v51 to v54** ran, all additive (six new tables, a trigger, three indexes, and four columns that are nullable or defaulted); `0.2.1` skips them, so the one-step binary rollback applies: `sudo mv /usr/local/bin/bridge /usr/local/bin/bridge.broken && sudo mv /usr/local/bin/bridge.old-20261011-202301 /usr/local/bin/bridge && sudo setcap cap_net_bind_service=+ep /usr/local/bin/bridge && sudo systemctl restart 1-bit-bridge`. | Done on the day: `/v1/health` `v0.2.1-38-gfeaf82f9`, protocol 1, the certificate unchanged (`AB:1B:79…76:3E`, to 2027-10-22), and the features add `dsdSilence`, `favoritesRevisions`, `firstIndexedAt`, `playlistListRevision` and `syncEvents`. On :7790, `GET /dlna/silence/dsd/11289600.dsf` returned a stereo DSF of 0x69 at 11,289,600 Hz, a HEAD on `2822400.dsf` 42,336,348 bytes (60 s), and `44100.dsf` a 404. `bridge doctor` 16 ok, 1 warn (`browser-opener`), exit 0. `ExtractorVersion` 22 → 23: the startup re-read stamped 229 rows and rewrote none, the scan done in about 50 s. The only WARNs were 26 `flac format parse failed … read magic: EOF`, the library's 26 zero-byte `.flac` files, which the re-reads since 2026-10-01 logged too. **Owed: the app side (iOS B318), a DSD pause on a Chord 2Go cast against this listener, on a device.** **Not run before the swap, on purpose: the NEW binary's `bridge doctor`.** Its codec and sidecar probes open `bridge.db`, so it would have run v51 to v54 under the running `0.2.1`; run doctor after the restart. |
| `v0.2.1-47-g112bdfa6` | 2026-10-12 15:00:24Z | **`<OPERATOR-SSH>` (the NUC) ONLY**: `main` at `112bdfa6` (B271, B328, B261, B224, B214, B257, B336 and B267), cross-compiled locally with go1.26.6 (`GOTOOLCHAIN=go1.26.6 CGO_ENABLED=0`) and `make build-all`'s ldflags, sha256 `8ff7abf3…22821df`, over `v0.2.1-38-gfeaf82f9`. Demo, tenants and home-pc NOT deployed; they remain on `0.2.1`. | **NONE.** `feaf82f9..112bdfa6` changes only a comment in `internal/config/config.go` (`UpscaleConfig.TargetBits`), `bridge.yaml` was not touched, and no migration was added (`internal/manifest/store.go` is unchanged), so the one-step binary rollback applies: `sudo mv /usr/local/bin/bridge /usr/local/bin/bridge.broken && sudo mv /usr/local/bin/bridge.old-20261012-170023 /usr/local/bin/bridge && sudo setcap cap_net_bind_service=+ep /usr/local/bin/bridge && sudo systemctl restart 1-bit-bridge`. Pre-deploy snapshot: `data/backups/2026-10-12T15-00-05Z` (`bridge backup --keep 0`, run by the old binary). | Done on the day: `/v1/health` `v0.2.1-47-g112bdfa6`, protocol 1, the certificate unchanged (`AB:1B:79…76:3E`), the feature set unchanged. `bridge doctor` (after the restart) 17 ok, 1 warn (`browser-opener`), 0 fail, exit 0. **`ExtractorVersion` 23 → 24** (B328's Vorbis joins): the startup re-read stamped 229 rows and rewrote none, done about 48 s after the restart; 21,771 live tracks, and no FLAC row carries a repeated GENRE, ALBUM, COMPOSER, CONDUCTOR or WORK, so the joins changed nothing here. The integrity variant sweep: 12,075 rows, all present, 0 deleted (B224 and B336's checks in the path). The only WARNs were the library's 26 known zero-byte `.flac` files; 0 ERROR, 0 restarts. |
| `v0.2.1-50-gdb46d5ed` | 2026-10-12 17:48:51Z | **`<OPERATOR-SSH>` (the NUC) ONLY**: `main` at `db46d5ed` (B246 and B262, plus the ledger PR #1192), cross-compiled locally with go1.26.6 (`GOTOOLCHAIN=go1.26.6 CGO_ENABLED=0`) and `make build-all`'s ldflags, sha256 `3eefff40…a35f205`, over `v0.2.1-47-g112bdfa6`. Demo, tenants and home-pc NOT deployed; they remain on `0.2.1`. | **NONE.** `112bdfa6..db46d5ed` adds no config key and no migration (`internal/config/` is untouched; `internal/manifest/store.go` gains only `OpenStore`'s symlink refusal), so the one-step binary rollback applies: `sudo mv /usr/local/bin/bridge /usr/local/bin/bridge.broken && sudo mv /usr/local/bin/bridge.old-20261012-194851 /usr/local/bin/bridge && sudo setcap cap_net_bind_service=+ep /usr/local/bin/bridge && sudo systemctl restart 1-bit-bridge`. Pre-deploy snapshot: `data/backups/2026-10-12T17-48-43Z` (`bridge backup --keep 0`, run by the old binary). | Done on the day. **Preflight for B262:** `bridge.db`, `-wal` and `-shm` in the data dir are real files, not links, since the new binary refuses to open a store through a symlink at any of them (and at `-journal`). `/v1/health` `v0.2.1-50-gdb46d5ed`, protocol 1, the certificate unchanged (`AB:1B:79…76:3E`), 31 features. No `ExtractorVersion` bump, so no re-read. Journal since the restart: 0 ERROR, 0 WARN; 0 restarts. `bridge doctor` (after the restart) 17 ok, 1 warn (`browser-opener`), 0 fail, exit 0. |
| `v0.2.1-65-g637efea9` | 2026-10-13 14:04:08Z | **`<OPERATOR-SSH>` (the NUC) ONLY**: `main` at `637efea9` (B346, B349, B273, B200, B268, B232, B241, B189 + B199 + B229, B192, B183, B361 and B358), cross-compiled locally with go1.26.6 (`GOTOOLCHAIN=go1.26.6 CGO_ENABLED=0`) and `make build-all`'s ldflags, sha256 `16945a21…6215`, over `v0.2.1-50-gdb46d5ed`. Demo, tenants and home-pc NOT deployed; they remain on `0.2.1`. | **Migration v55** (B268, `tracks_fts_row`). An older binary still opens the migrated store: `migrate()` never refuses a newer `user_version`, and the new triggers are SQL that keep the map. So the one-step binary rollback applies: `sudo mv /usr/local/bin/bridge /usr/local/bin/bridge.broken && sudo mv /usr/local/bin/bridge.old-20261013-160407 /usr/local/bin/bridge && sudo setcap cap_net_bind_service=+ep /usr/local/bin/bridge && sudo systemctl restart 1-bit-bridge`. No config key. Pre-deploy snapshot: `data/backups/2026-10-13T14-03-49Z` (`bridge backup --keep 0`, run by the old binary). | Done on the day. Preflight: `bridge.db`, `-wal` and `-shm` are real files (B262). `/v1/health` `v0.2.1-65-g637efea9`, protocol 1, the certificate unchanged (`AB:1B:79…76:3E`), 31 features, endpoints unchanged (the Tailscale ULA kept, as B199 intends). No `ExtractorVersion` bump, so no re-read. Journal since the restart: 0 ERROR, 0 WARN (no `tracks_fts row map rebuilt` line, so the v55 fill found the index consistent); 0 restarts. `bridge doctor` 18 ok, 1 warn (`browser-opener`), 0 fail, exit 0. B361 is kqueue-only and does not apply on this Linux host. |
| `v0.2.1-76-g400ce081` | 2026-10-14 07:01:28Z | **`<OPERATOR-SSH>` (the NUC) ONLY**: `main` at `400ce081` (B342, B241 part 2, B364, B363, B175, B181, B184, B182, B186 and B118), cross-compiled locally with go1.26.6 (`GOTOOLCHAIN=go1.26.6 CGO_ENABLED=0`) and `make build-all`'s ldflags, sha256 `2ec58413…ba27`, over `v0.2.1-65-g637efea9`. Demo, tenants and home-pc NOT deployed; they remain on `0.2.1`. | **NONE.** `637efea9..400ce081` adds no config key and no migration; `ExtractorVersion` goes 24 → 25 (B118); the skip gate is `existing.ExtractorVersion >= ExtractorVersion`, so a rollback (version-24) binary treats every row stamped 25 as current and re-reads nothing, keeping the v25 rows' values. The one-step binary rollback applies: `sudo mv /usr/local/bin/bridge /usr/local/bin/bridge.broken && sudo mv /usr/local/bin/bridge.old-20261014-090128 /usr/local/bin/bridge && sudo setcap cap_net_bind_service=+ep /usr/local/bin/bridge && sudo systemctl restart 1-bit-bridge`. Pre-deploy snapshot: `data/backups/2026-10-14T07-01-20Z` (`bridge backup --keep 0`, run by the old binary). | Done on the day. Preflight: `bridge.db`, `-wal` and `-shm` are real files (B262). `/v1/health` `v0.2.1-76-g400ce081`, protocol 1, the certificate unchanged (`AB:1B:79…`), 31 features. The `ExtractorVersion` bump re-read 229 version-stale rows: all stamped, none rewritten (B181's diff guard holds; this library has no Ogg file), and the scan tail ended 35 s after the restart. Journal since the restart: 0 ERROR; 26 WARN, all the pre-existing `flac format parse failed … read magic: EOF` on 26 ZERO-BYTE `.flac` files in the library (the old binary logged the same 52 times in the 7 days before); 0 restarts. `bridge doctor` 18 ok, 1 warn, 0 fail. B241's follow-up done: `POST /api/upscale/failures/retry` on the loopback admin cleared 50 failure records, so the sweeper re-attempts the sources struck under the old reference. |
| `v0.2.1-92-gb1496f7f` | 2026-10-14 20:49:54Z | **`<OPERATOR-SSH>` (the NUC) ONLY**: `main` at `b1496f7f` (B215, B142, B168, B260, B85, B157, B190, B146, B191, B125 and B132), cross-compiled locally with go1.26.6 (`GOTOOLCHAIN=go1.26.6 CGO_ENABLED=0`) and `make build-all`'s ldflags, sha256 `86f92ca9…cb94`, over `v0.2.1-76-g400ce081`. Demo, tenants and home-pc NOT deployed; they remain on `0.2.1`. | **NONE.** `400ce081..b1496f7f` adds no config key and no migration, and `ExtractorVersion` stays 25. The one-step binary rollback applies: `sudo mv /usr/local/bin/bridge /usr/local/bin/bridge.broken && sudo mv /usr/local/bin/bridge.old-20261014-224949 /usr/local/bin/bridge && sudo setcap cap_net_bind_service=+ep /usr/local/bin/bridge && sudo systemctl restart 1-bit-bridge`. Pre-deploy snapshot: `data/backups/2026-10-14T20-49-22Z` (`bridge backup --keep 0`, run by the old binary). | Done on the day. Preflight: `bridge.db`, `-wal` and `-shm` are real files (B262). `/v1/health` `v0.2.1-92-gb1496f7f`, protocol 1, the certificate unchanged (`AB:1B:79…`), 31 features, `upscaleEnabled` true (B142's shared sox probe answered). Journal for the first three minutes after the restart: 0 ERROR, 0 WARN, 0 restarts; with no `ExtractorVersion` bump the startup scan re-read nothing, so the 26 zero-byte `.flac` files did not warn. `bridge doctor` 18 ok, 1 warn (`browser-opener`, headless), 0 fail. |
| `v0.2.1-101-g6e540f8e` | 2026-10-15 14:02:10Z | **`<OPERATOR-SSH>` (the NUC) ONLY**: `main` at `6e540f8e` (B165, B163, B160, B164, B169, B404, B384 and B185, plus the ledger PR #1236), cross-compiled locally with go1.26.6 (`GOTOOLCHAIN=go1.26.6 CGO_ENABLED=0`) and `make build-all`'s ldflags, sha256 `b8dab7b3…55e4`, over `v0.2.1-92-gb1496f7f`. Demo, tenants and home-pc NOT deployed; they remain on `0.2.1`. | **NONE.** `b1496f7f..6e540f8e` adds no config key and no migration (B185's ladder lock serializes the existing ladder and adds no step), and `ExtractorVersion` stays 25. The one-step binary rollback applies: `sudo mv /usr/local/bin/bridge /usr/local/bin/bridge.broken && sudo mv /usr/local/bin/bridge.old-20261015-160210 /usr/local/bin/bridge && sudo setcap cap_net_bind_service=+ep /usr/local/bin/bridge && sudo systemctl restart 1-bit-bridge`. Pre-deploy snapshot: `data/backups/2026-10-15T14-01-52Z` (`bridge backup --keep 0`, run by the old binary). | Done on the day. Preflight: `bridge.db`, `-wal` and `-shm` are real files (B262); 250 GB free. `/v1/health` `v0.2.1-101-g6e540f8e`, protocol 1, the certificate unchanged (`AB:1B:79…`), 31 features, `upscaleEnabled` true; `getcap` reads `cap_net_bind_service=ep`. Journal for the first three minutes after the restart: 0 ERROR, 0 WARN, 0 restarts. `bridge doctor` 18 ok, 1 warn (`browser-opener`, headless), 0 fail. |
| `v0.2.1-105-g1b35dbd9` | 2026-10-16 07:36:42Z | **`<OPERATOR-SSH>` (the NUC) ONLY**: `main` at `1b35dbd9` (B84 #1246, B155 #1247, B48 #1248, plus the ledger PR #1245), cross-compiled locally with go1.26.6 (`GOTOOLCHAIN=go1.26.6`) and `make build-all`'s ldflags, sha256 `a87c66d4…6211`, over `v0.2.1-101-g6e540f8e`. Demo, tenants and home-pc NOT deployed; they remain on `0.2.1`. The owner approved this batch on 2026-10-16. | **NONE.** `6e540f8e..1b35dbd9` adds no config key (`dlna.allowTsnet` already existed and is now documented as reserved), no migration, and `ExtractorVersion` stays 25. The one-step binary rollback applies: `sudo mv /usr/local/bin/bridge /usr/local/bin/bridge.broken && sudo mv /usr/local/bin/bridge.old-20261016-093638 /usr/local/bin/bridge && sudo setcap cap_net_bind_service=+ep /usr/local/bin/bridge && sudo systemctl restart 1-bit-bridge`. Pre-deploy snapshot: `data/backups/2026-10-16T07-36-29Z` (`bridge backup --keep 0`, run by the old binary). | Done on the day. Preflight: `bridge.db`, `-wal` and `-shm` are real files (B262); 258 GB free. `/v1/health` `v0.2.1-105-g1b35dbd9`, protocol 1, `certNotAfter` 2027-10-22 (unchanged), 31 features, `upscaleEnabled` true; `getcap` reads `cap_net_bind_service=ep`. Journal since the restart: 0 ERROR, 0 WARN, 0 restarts. `bridge doctor` 18 ok, 1 warn (`browser-opener`, headless), 0 fail. **B48 checked on the host:** `GET http://<NUC-LAN-IP>:7790/dlna/description.xml` answers 200 (1,443 B); the same request to the host's tailnet address `<NUC-TAILNET-IP>:7790` is reset (curl exit 56), as the served-address filter intends. Since this deploy, probe DLNA from the host or the LAN, never over the tailnet. |
| `v0.2.1-124-g27108208` | 2026-10-18 13:21:29Z | **`<OPERATOR-SSH>` (the NUC) ONLY**, after the local fixture (13:17:19Z): `main` at `27108208` (#1249–#1276; the runtime changes are #1249, #1252, #1253, #1254, #1257, #1258, #1269, #1270, #1271, #1272, #1273, #1274 and #1276, the rest docs), cross-compiled locally with go1.26.6 (`GOTOOLCHAIN=go1.26.6 CGO_ENABLED=0`) and `make build-all`'s ldflags, sha256 `edef9db1…0784d`, over `v0.2.1-105-g1b35dbd9`. Demo, tenants and home-pc NOT deployed (home-pc unreachable: not a tailnet peer, no LAN answer). The owner approved this deploy on 2026-10-18. | **Migrations v56 (#1272), v57 (#1273) and v58 (#1276), all additive; no config key.** The runner applies migrations above `PRAGMA user_version` and never refuses a newer database, so the one-step binary rollback applies: `sudo mv /usr/local/bin/bridge /usr/local/bin/bridge.broken && sudo mv /usr/local/bin/bridge.old-20261018-152129 /usr/local/bin/bridge && sudo setcap cap_net_bind_service=+ep /usr/local/bin/bridge && sudo systemctl restart 1-bit-bridge`. `ExtractorVersion` 25 → 26 (#1257), so the first start re-stamps every track. Pre-deploy snapshot: `data/backups/2026-10-18T13-20-52Z` (199 MB, `bridge backup --keep 0`, run by the old binary). | Done on the day. `/v1/health` protocol 1, the certificate unchanged (`AB:1B:79…76:3E`, `certNotAfter` 2027-10-22), 33 features (adds `playlistFiles` and `playlistFilesPaged`). `PRAGMA user_version` 55 → 58 (read-only, through Python's sqlite3; the host has no `sqlite3`), all 21,550 tracks stamped 26. Smart-playlist regeneration at +120 s, `families=12`; `smart_playlist_served` holds 170 rows across 5 discovery shelves. The startup scan settled 48 s after the restart. 26 playlist files indexed; the variant sweep found 11,928 present, 0 deleted. Journal: 0 ERROR, 0 panic, 1 WARN, `cert SANs are stale` (an IPv6 ULA the LAN card picked up, which the 2026-09-20 certificate does not name; it predates the deploy, and the next row's B457 closes it). `bridge doctor` 17 ok, 3 warn (`browser-opener`, `tls-cert-sans`, `name-collisions`), 0 fail. The runbook's text-only grep was blind to this host's JSON journal (B455, fixed with these rows). |
| `v0.2.1-133-gf67d0dac` | 2026-10-19 00:57:40Z | **`<OPERATOR-SSH>` (the NUC) ONLY**, after the local fixture (00:54:21Z): `main` at `f67d0dac` (#1277 Go 1.27.2 and B452, #1278 the codeql pin, Dependabot #1179, #1263, #1266 and #1267, #1279 B456, #1280 B457, #1262 tailscale.com 1.104.1), cross-compiled locally with go1.27.2 (`GOTOOLCHAIN=go1.27.2`) and `make build-all`'s ldflags, sha256 `b245ecef…69f59`, over `v0.2.1-124-g27108208`. Demo, tenants and home-pc NOT deployed (home-pc still unreachable at 00:52 and 00:55Z). | **NONE.** `27108208..f67d0dac` adds no config key and no migration (the top migration is v58 at both), and `ExtractorVersion` stays 26. The one-step binary rollback applies: `sudo mv /usr/local/bin/bridge /usr/local/bin/bridge.broken && sudo mv /usr/local/bin/bridge.old-20261019-025740 /usr/local/bin/bridge && sudo setcap cap_net_bind_service=+ep /usr/local/bin/bridge && sudo systemctl restart 1-bit-bridge`. Pre-deploy snapshot: `data/backups/2026-10-19T00-57-04Z` (run by the old binary). | Done on the day. `/v1/health` protocol 1, the certificate unchanged (`AB:1B:79…76:3E`), the same 33 features. `PRAGMA user_version` 58. **B457 checked on the host:** the endpoint list went from 6 entries to 5 (the LAN card's IPv6 ULA is held back; the Tailscale ULA stays), serve logged the held-back address once (`address not advertised: the TLS certificate does not name it`), and `tls-cert-sans` is ok again and names the held-back address; no "no LAN IPv4 address is advertised" warning. `bridge doctor` 18 ok, 2 warn (`browser-opener`, `name-collisions`), 0 fail. Smart-playlist regeneration at +120.6 s, `families=12`. No re-read; the scan settled ~14 s after the restart (21,550 tracks), and the variant sweep found 11,928 present, 0 deleted. Journal, counted the JSON-aware way: 0 ERROR, 0 panic, 1 WARN (the B457 line), 0 restarts. The old process's memory peak at stop was 27.4G, within the unit's recent range (33.2G on 10-14). |
| `v0.2.1-214-g8f3d3934` | 2026-10-31 18:17:07Z | **`<OPERATOR-SSH>` (the NUC) ONLY**, the first v0.2.2 release candidate, before the tag (release playbook §3 step 3; the owner asked for it on 2026-10-31): `main` at `8f3d3934`, cross-compiled locally with go1.27.3 and `make build-all`'s ldflags, sha256 `64d5985a…cb8e84`, installed `arsenie:arsenie` 755 as before with `cap_net_bind_service`, over `v0.2.1-133-gf67d0dac`. The public demo and home-pc NOT deployed; of the tenants, `bridge@demo` alone took it (the next row). | **`output`** (#1285, B473; `output.player` since #1307, B470 PR 4a), not written here: `bridge.yaml` is untouched (copy `bridge.yaml.bak-20261031-181658-pre022`), and nothing writes the block by itself, only `bridge output dac bind`, the console's Player page or an edit. **A rollback to a binary before #1285 (this row's predecessor, or `0.2.1`) needs any `output` block removed first: the older binary refuses unknown keys.** Whole numbers are read strictly from this window (B528, B533): a fraction or a leading zero in a whole-number setting stops the new binary from starting; this host's config loads under it. Migrations **v59 and v60** (B513, #1317), additive columns, which the older binary skips. With no `output` block, the one-step binary rollback applies: `sudo mv /usr/local/bin/bridge /usr/local/bin/bridge.broken && sudo mv /usr/local/bin/bridge.old-20261031-191706 /usr/local/bin/bridge && sudo chown arsenie:arsenie /usr/local/bin/bridge && sudo setcap cap_net_bind_service=+ep /usr/local/bin/bridge && sudo systemctl restart 1-bit-bridge`. Pre-deploy snapshot: `data/backups/2026-10-31T18-16-58Z` (`bridge backup --keep 0`, run by the old binary). | Done on the day. `/v1/health` `v0.2.1-214-g8f3d3934`, the certificate unchanged (`AB:1B:79…76:3E`, the same expiry). **`ExtractorVersion` 26 → 30**: the re-read finished in under a minute, 229 rows stamped through the settle and 0 rewritten. The variant sweep found all 11,961 present; the sample-format backfill read 17 rows and gained 17. DLNA, SSDP, mDNS and the console up; 0 restarts; RSS 149 MB (the unit's 16.6 GiB is page cache). Journal: 1 ERROR, the updater's GitHub poll (`github rate limit exceeded`, environmental); WARN: one `address not advertised` (the LAN card's IPv6 ULA the certificate does not name, B457) and MusicBrainz `503 search timed out` retries (upstream; "upstream answered" follows). Watched at +10, +20 and +30 min (18:40, 18:50 and 19:00Z): active, 0 restarts, the version and fingerprint unchanged; the journal's 10 WARN and ERROR lines (7+1 MusicBrainz retries, the rate limit, the ULA) all from the first minutes, none after. **Clean at +30 min; no rollback.** |
| `v0.2.1-214-g8f3d3934` | 2026-10-31 18:29:49Z | **One hosted tenant, `bridge@demo`** (the operator's own tenant, not the public demo), a canary before the tag (release playbook §3 step 4; the owner, 2026-10-31: one tenant, to see whether there are issues, and the rest after the release, from the artifact). The same binary, staged as `releases/v0.2.1-214-g8f3d3934/bridge` (`root:root` 755, sha256 `64d5985a…` checked on arrival and after the install) and run through the drop-in `bridge@demo.service.d/50-canary-0.2.2.conf` (an `ExecStart=` override). **`current` untouched** (`releases/0.2.1`): the other 24 active tenants stayed on `0.2.1`. | Against the tenant's `0.2.1`: **`output`** (the previous row), which its config does not hold, since the config loads under both binaries. Migrations **v51 to v60** (tables, columns and one delete trigger), which `0.2.1` skips: its `migrate()` skips any version at or below `user_version`, never refuses a newer one, and has no `SELECT *` or column-less `INSERT`. Rollback while the drop-in stood: `sudo rm /etc/systemd/system/bridge@demo.service.d/50-canary-0.2.2.conf && sudo systemctl daemon-reload && sudo systemctl restart bridge@demo` (`0.2.1` opens the v60 database). Pre-deploy backup in the tenant's data dir: `data/backups/2026-10-31T18-29-35Z`. **The drop-in was removed at the rollout** (the `0.2.2` tenants row). | Done on the day. Preflight: the tenant's config loads under both binaries as `bt-demo` (`bridge cert info --json`, exit 0, no stderr); the template's 20 managed settings and 5 managed controls exist in the candidate; no connection open. After: the unit active, 0 restarts; `user_version` 50 → 60, and its one track re-read at `ExtractorVersion` 30. Through the proxy, `/v1/health` 200 on :443 and :8443 (`ssl_verify_result=0`, `v0.2.1-214-g8f3d3934`); the console `302 → /login?next=%2F` and `/login` 200. The tenant's journal 0 WARN and 0 ERROR, the conductor's the same; no HAProxy backend DOWN. Watched at +10, +20 and +30 min (18:40, 18:50 and 19:00Z): `bridge@demo` active, 0 restarts, 0 WARN or ERROR; 25 tenants active, 0 failed units, `current` still `0.2.1`, the conductor clean, 200 through the proxy with the certificate verified. **Clean at +30 min; no rollback.** The control plane's record has the rest. |
| `v0.2.1-216-gc3dd838d` | 2026-11-01 01:31:43Z | **`<OPERATOR-SSH>` (the NUC) ONLY**, the final candidate: `main` at `c3dd838d`, the first candidate plus B610 (#1373) and B612 (#1374), sha256 `0de9e5af…`, `arsenie:arsenie` 755 with `cap_net_bind_service`, over `v0.2.1-214-g8f3d3934`. The public demo, the tenants and home-pc NOT deployed. | **NONE.** `8f3d3934..c3dd838d` adds no config key and no migration (B612's switch writes `output.player.openhome`, which the first candidate already has), and `ExtractorVersion` stays 30, so no re-read. The one-step binary rollback applies: `sudo mv /usr/local/bin/bridge /usr/local/bin/bridge.broken && sudo mv /usr/local/bin/bridge.old-20261101-023140 /usr/local/bin/bridge && sudo chown arsenie:arsenie /usr/local/bin/bridge && sudo setcap cap_net_bind_service=+ep /usr/local/bin/bridge && sudo systemctl restart 1-bit-bridge`. Pre-deploy snapshot: `data/backups/2026-11-01T01-31-38Z`. | Done on the day. `/v1/health` answers with the certificate unchanged; 0 restarts. The journal: SSDP and DLNA up (11 lines) and 1 WARN, the known IPv6 ULA (B457). |
| `0.2.2` | 2026-11-01 02:24:44Z | **`<OPERATOR-SSH>` (the NUC)**, from the RELEASE ARTIFACT (`1-bit-bridge_0.2.2_linux_amd64.tar.gz`; the `bridge` inside it sha256 `7345f093…`), over the final candidate `v0.2.1-216-gc3dd838d`. The tag `v0.2.2` is `2012195e`, published as the latest release at 02:23:33Z. | **NONE.** `c3dd838d..2012195e` changes only the README's status line (#1375): no config key, no migration, `ExtractorVersion` 30. The one-step binary rollback applies: `sudo mv /usr/local/bin/bridge /usr/local/bin/bridge.broken && sudo mv /usr/local/bin/bridge.old-20261101-032440 /usr/local/bin/bridge && sudo chown arsenie:arsenie /usr/local/bin/bridge && sudo setcap cap_net_bind_service=+ep /usr/local/bin/bridge && sudo systemctl restart 1-bit-bridge`. Pre-deploy snapshot: `data/backups/2026-11-01T02-24-39Z`. Against `0.2.1`, the one new block is `output` (the first candidate's row). | Done on the day. `/v1/health` `0.2.2`, the certificate unchanged, 0 restarts. |
| `0.2.2` | 2026-11-01 02:28:08Z | **The public demo** (`1-bit-bridge-demo`, `bridge.1-bit.app`), the same artifact, over `0.2.1`. | Against the demo's `0.2.1`: **`output`. Before rolling back to `0.2.1`, remove any `output` block: `0.2.1` refuses unknown keys.** Nothing writes it by itself, only `bridge output dac bind`, the console's Player page or an edit. Migrations v51 to v60 run, all additive, and `0.2.1` opens the migrated database. With no `output` block, the one-step binary rollback applies: `/usr/local/bin/bridge-demo.old-20261101-022805` (the `0.2.1` artifact), through `.env.demo` (`SVC=1-bit-bridge-demo`, `REMOTE_BIN=/usr/local/bin/bridge-demo`). Pre-deploy backup: `/srv/onebit-demo/data/backups/2026-11-01T02-27-25Z`. | Done on the day. `/v1/health` `0.2.2`, the same fingerprint, 0 restarts. **`ExtractorVersion` 22 → 30**: the startup scan re-reads every track once. The journal's only WARN is the known stale-SAN line (B232: never rotate the demo's certificate). |
| `0.2.2` | 2026-11-01 02:30:12–02:30:40Z | **All 25 active hosted tenants**, the same artifact installed as `releases/0.2.2` (sha256 checked) with `current` pointed at it, over `0.2.1` (24 tenants) and the canary (`bridge@demo`, whose drop-in was removed). home-pc NOT deployed. | Against `0.2.1`: **`output`**, as for the demo: **remove any `output` block before rolling back to `0.2.1`**, which refuses unknown keys; nothing writes it by itself. Migrations v51 to v60, additive, which `0.2.1` skips. Rollback: `L=/usr/local/lib/1-bit-bridge; sudo ln -sfn $L/releases/0.2.1 $L/current.new && sudo mv -T $L/current.new $L/current`, then restart each active `bridge@` unit. | Done on the day. Preflight: every active tenant's config loads under `0.2.2` as its own user. Restarted one at a time, 02:30:12 to 02:30:40Z, each healthy at once with 0 restarts, none busy; 0 failed units. From outside, 25 of 25 answer `/v1/health` `0.2.2` with 200 and a verified certificate. The conductor 0 WARN and 0 ERROR; the tenants' journals 2 WARN, MusicBrainz search retries after the re-read (**`ExtractorVersion` 22 → 30**). The control plane's record has the rest. |
| `0.2.3` | 2026-11-05 23:23:03Z | **`<OPERATOR-SSH>` (the NUC)**, from the RELEASE ARTIFACT (`1-bit-bridge_0.2.3_linux_amd64.tar.gz`; the `bridge` inside it sha256 `263a4fdf…`), `arsenie:arsenie` 755 with `cap_net_bind_service`, over the candidate `v0.2.2-30-g0ddb8c72` (22:43:30Z), the same commit. The tag `v0.2.3` is `0ddb8c72`, published as the latest release at 23:19:00Z. | **NONE.** `v0.2.2..v0.2.3` adds no config key and no migration, and `ExtractorVersion` stays 30, so no re-read. New on disk: `.bridge.yaml.datadir` beside the config (the release's upgrade notes), which `0.2.2` never reads. The one-step binary rollback applies: `sudo mv /usr/local/bin/bridge /usr/local/bin/bridge.broken && sudo mv /usr/local/bin/bridge.old-20261105-232303 /usr/local/bin/bridge && sudo chown arsenie:arsenie /usr/local/bin/bridge && sudo setcap cap_net_bind_service=+ep /usr/local/bin/bridge && sudo systemctl restart 1-bit-bridge`. Pre-deploy snapshot: `data/backups/2026-11-05T23-22-55Z`. | Done on the day. `/v1/health` `0.2.3`, the certificate unchanged, 0 restarts. `bridge doctor` exit 0 (19 ok, 2 warn: `browser-opener`, no browser on this host, and `name-collisions`, one group in the library). Watched 20 minutes: 0 WARN, 0 ERROR. |
| `0.2.3` | 2026-11-05 23:43:31Z | **The Raspberry Pi test renderer** (Volumio, unit `1-bit-bridge`, arm64): `1-bit-bridge_0.2.3_linux_arm64.tar.gz` (the `bridge` inside it sha256 `913edea1…`), over the same candidate. The box had no ALSA sound card at the time, so nothing was playing. | **NONE**, as above. Rollback: move `/data/1-bit-bridge/bin/bridge.old-v0.2.2-30-g0ddb8c72-20261105-234331` back to `/data/1-bit-bridge/bin/bridge`, then restart the unit. | Done on the day. `/v1/health` `0.2.3`, the fingerprint unchanged, 0 restarts, 0 WARN and 0 ERROR. `bridge doctor` exits 1 on `dac` alone ("No DAC found on this box"), and the candidate binary says the same: it is about the missing card, not this release. |
| `0.2.3` | 2026-11-05 23:45:13Z | **The public demo** (`1-bit-bridge-demo`, `bridge.1-bit.app`), the amd64 artifact, over `0.2.2`. The token and `demo.tokenSHA256` untouched. | **NONE.** The one-step binary rollback applies: `/usr/local/bin/bridge-demo.old-20261105-234513` (the `0.2.2` artifact), through `.env.demo` (`SVC=1-bit-bridge-demo`, `REMOTE_BIN=/usr/local/bin/bridge-demo`). Pre-deploy backup: `/srv/onebit-demo/data/backups/2026-11-05T23-45-04Z`. | Done on the day. `/v1/health` `0.2.3`, a valid public certificate, `demoMode`, the same fingerprint, 0 restarts. The refusals as before: `DELETE /v1/atlas-harvest/credential` and the upscale mutations 403 `demo_read_only`, the other write routes 404 or 405. The manifest's 183 tracks, as before; a ranged download 206. Watched 15 minutes. The journal's WARNs: the known stale-SAN line (B232: never rotate the demo's certificate), the transcode scratch's `disk probe` line (8 a day before this deploy too), and the 7 refusals the check itself asked for. |
| `0.2.3` | 2026-11-06 00:00:33–00:02:28Z | **All 29 active hosted tenants**, the same artifact installed as `releases/0.2.3` (`root:root` 755, sha256 checked on arrival and after the install) with `current` pointed at it at 00:00:32Z, over `0.2.2`. home-pc NOT deployed. | **NONE.** Rollback: `L=/usr/local/lib/1-bit-bridge; sudo ln -sfn $L/releases/0.2.2 $L/current.new && sudo mv -T $L/current.new $L/current`, then restart each active `bridge@` unit. | Done on the day. Preflight: every tenant's config loads under `0.2.3` as its own user (`cert info` and `serve --validate-config`, 29 of 29; a missing config exits 2, the control). Restarted one at a time, the operator's `demo` first, each healthy within 1.4 s with 0 restarts; one tenant with bytes moving at 00:01:13Z was left, and restarted at 00:02:28Z in a gap between transfers. From outside, 29 of 29 answer `/v1/health` `0.2.3` with 200 on :443 and :8443 and a verified certificate, and their consoles `302` to `/login`, which answers 200. At +10, +20 and +30 minutes: 0 failed units, 0 off target, the tenants' journals and the conductor 0 WARN and 0 ERROR, no HAProxy backend DOWN or UP, the dashboard's `bridgesUp` 29 and `disagreements` 0. The control plane's record has the rest. |
| `0.2.4` | 2026-11-28 06:27:00Z | **The Raspberry Pi test renderer** (Volumio, unit `1-bit-bridge`, arm64), from the RELEASE ARTIFACT (the linux_arm64 archive; the `bridge` inside it sha256 `ed300e73…`), over the release candidate `v0.2.3-152-ge1f86c4a`, by a detached swap. The tag `v0.2.4` is `762e53d6` (annotated), published as the latest release at 06:18:10Z. | `v0.2.3..v0.2.4` adds five config keys and takes the schema from 60 to 62 and `ExtractorVersion` from 30 to 33, so the first scan re-reads the library's tags. Pre-swap snapshot verified: schema 62, 23,630 tracks. Rollback: `cp -p` `/data/1-bit-bridge/bin/bridge.old-v0.2.3-152-ge1f86c4a-20261128-062700Z` to `/data/1-bit-bridge/bin/.bridge.rollback.part`, `mv -f` that onto `/data/1-bit-bridge/bin/bridge`, then `sudo -n systemctl restart 1-bit-bridge`. | Done on the day. Active with 0 restarts; the running binary's sha256 is the arm64 artifact's. `/v1/health` `0.2.4`, the fingerprint unchanged; the console and the LAN console 200. `bridge doctor` exit 0 (27 ok, 3 known warnings). `player-dsd.json` unchanged; DSD native 64/128/256 on the Mytek profile. Watched 20 minutes: 0 ERROR, 0 WARN, 0 panic. |
| `0.2.4` | 2026-11-28 06:48:19Z | **The public demo** (`1-bit-bridge-demo`, `bridge.1-bit.app`), the linux_amd64 archive (the `bridge` inside it sha256 `629fe043…`), `root:root` 755 with no capability, over the candidate `v0.2.3-150-g29df3a4a` (deployed 2026-11-26), by a detached swap. The operator unit `1-bit-bridge` on the same host untouched; it stays inactive. | As above. Pre-swap snapshot verified: schema 62, 211 tracks. Rollback: move `/usr/local/bin/bridge-demo.old-v0.2.3-150-g29df3a4a-20261128-064819Z` (the candidate) back, then restart `1-bit-bridge-demo`. The older `0.2.3` artifact copy is `bridge-demo.old-0.2.3-20261126-213159`. | Done on the day. `/v1/health` `0.2.4` with `demoMode`, the public certificate verified, the fingerprint unchanged (`D3:72:C4:BD…`). The refusals: `DELETE /v1/atlas-harvest/credential` and `POST /v1/upscale` 403 `demo_read_only`, `PUT /v1/outputs/x/dsd` 404 `local_outputs_not_supported`. The manifest 200 with its 211 tracks; a ranged download 206. Watched 15 minutes: 10 WARN, all explained: the known stale-SAN line (B232), the `disk probe` line, 3 from the refusal probes, and 5 `401`s from a first probe run sent with an empty token by mistake. |
| `0.2.4` | 2026-11-28 07:05:48–07:22:08Z | **All 67 active hosted tenants**, the same artifact installed as `releases/0.2.4` (`root:root` 755, sha256 checked on arrival and after the install) with `current` pointed at it at 07:05:39Z, over `0.2.3`. | Five new keys in `0.2.4`, none of them in the tenant template; `0.2.3` serves schema 62. Rollback: `L=/usr/local/lib/1-bit-bridge; sudo ln -sfn $L/releases/0.2.3 $L/current.new && sudo mv -T $L/current.new $L/current`, then restart each active `bridge@` unit. `releases/0.2.3` is kept. | Done on the day. Preflight: every tenant's config loads under `0.2.4` as its own user (`cert info --json` with no stderr, and `serve --validate-config`, 67 of 67; a missing config exits 1, the control). Restarted one at a time, the canary pair first (the operator's `demo` at 07:05:48Z, then one more at 07:06:02Z), then the other 65 by 07:22:08Z, each idle-gated on its socket's byte deltas (none was busy) and behind a load guard, 10 s apart; each healthy at once on `releases/0.2.4` with 0 restarts. After the roll: 67 active, 0 failed units, 67 answering `0.2.4` and 67 running from `releases/0.2.4`; the conductor 0 WARN and 0 ERROR. The tenants' journals: 44 ERROR `updater: github rate limit exceeded` (each start's anonymous release check, all from one IP; B1057) and 1 WARN, a MusicBrainz search retry (the re-read). From outside, 134 of 134 (:443 and :8443, `curl --resolve` with each tenant's hostname) answer `0.2.4` with 200 and a verified certificate, and the `demo` tenant's console `302`s to `/login`. At +10, +20 and +30 minutes (07:35Z, 07:46Z, about 07:56Z): all 67 on `0.2.4` by health and by exe, 0 failed units, only the known journal classes (B1057's updater rate limit, one MusicBrainz retry), and 134 of 134 from outside. Clean at +30; no rollback. The control plane's record has the rest. |

### `v0.2.0` post-deploy checklist

Run on **each** host, in order. The lyrics items are the #849 / #850 / #851
verification that was written on 2026-09-06 and never run — those PRs have
been live on bridge.ars.md since the `-154` deploy, so the numbers are
measurable today, and the v0.2.0 restart is the first scan cycle anyone will
be watching.

**Scope: the five DEPLOYED endpoints** — bridge.ars.md (`1-bit-bridge`), the
three hosted tenants (`bridge@demo`, `bridge@t26f0939137`, `bridge@t0ae4e78fa1`)
and the public demo (`1-bit-bridge-demo`). **home-pc is NOT on v0.2.0** — the
standing default is never to deploy it without an explicit ask — and is outside
this checklist; when it is brought forward, items 1–2 apply to it afresh and
item 2's re-extraction expectation is live there.

1. **Version and flags.** `curl -s https://<host>/v1/health | jq '.serverVersion, .features'` —
   expect `0.2.0` (bare, on the release artifact) and `lyrics` present;
   `dsdRender` present on a host with the ffmpeg `dsd_*` decoders; `dlnaArtwork`
   ABSENT on bridge.ars.md and the demo (public mode never starts the DLNA
   listener) and present on home-pc if `dlna.enabled` is on there.
2. **Version-stale re-extraction: NONE on this deploy — measured, not inferred.** Every
   deployed host was on `-216` before 0.2.0, and `-216` already carried
   `ExtractorVersion` 10 (7 → 8 went live with `-191` on 2026-09-10, 8 → 10
   with `-207` on 2026-09-15; `-216` and `v0.2.0` are both 10). The persisted
   stamps agree — `SELECT extractor_version, COUNT(*) FROM tracks GROUP BY 1`,
   read-only on each live DB at 12:58Z: bridge.ars.md `10 × 21,460`, tenants
   `10 × 1` / `10 × 4` / `10 × 1`, demo `10 × 183` — no row below 10, so the
   skip gate (`existing.ExtractorVersion >= ExtractorVersion`) had no
   version-stale leg to take. That is all the histogram proves: the same
   `reExtractUnchanged` path also serves a current-version row whose sidecar
   lyrics drifted or whose local artwork needs recovering, so "re-read
   nothing" is not a claim it can carry. The scan metric beside it: the
   operator bridge's startup scan reached its duplicate-stamping tail eleven
   minutes after the restart (11:46:18 → 11:57:57). This item expected 7 → 10 here because it was written against
   `-154`; it applies to a host brought forward from before `-207` (home-pc —
   see the scope note), where the startup scan re-reads every audio file
   once: expect `scanState.isScanning: true` for a long time on a mounted
   library, and `tracksIndexed` back at the pre-deploy value when it ends. A
   count that dropped means suppression or reaping changed something and
   wants the Duplicates page before anything else.
3. **#850, steady state — OPEN, and the journal grep is NOT the detector.**
   The scanner logs nothing per re-read: `re-extract (version-stale)` is an
   ERROR line (an extraction that FAILED on the version-stale leg), so
   `journalctl -u <unit> --since '<restart>' --no-pager | grep -c 're-extract'`
   — `<unit>` is `1-bit-bridge` on bridge.ars.md, `bridge@<tenant>` on a
   hosted tenant, `1-bit-bridge-demo` on the demo; the wrong unit reads as a
   clean zero — counts failures, and its zero on all five units (2026-09-18)
   says only that nothing failed. The #850 class (`reExtractUnchanged` →
   `versionStampOnly`) leaves no log line and no `indexed_at` churn; what
   shows it is item 4's wall-clock, and after a version bump the stamp
   histogram in item 2 (every row at the current version = the version-stale
   leg is spent). Run the grep anyway — a non-zero is a real extraction error
   on a file the phone will now miss.
4. **Scan wall-clock, cycle over cycle — OPEN.** From the journal's scan
   start/finish lines on two consecutive periodic scans, same unit rule as
   3. This is the #850 detector; the number to record is the steady state.
5. **#849, silent by nature — OPEN.** Add a `.lrc` beside a track on the
   library root, trigger a scan (`POST /api/scan` on a loopback console; a
   restart on a public one), and confirm the phone receives the lyrics on a
   DELTA sync — `/v1/manifest?since=` carries the track with a new
   `lyricsTag` — not only on a full sync. Remove the file afterwards and
   confirm the row goes.
6. **Nightly fuzz.** The next `fuzz.yml` run is green and the matrix shows
   **39** targets — the list is discovered from the tree, so the count is the
   check that the new `internal/lyrics` target was picked up.
7. **Config keys.** `bridge doctor --config <path>` exits 0 BEFORE any edit
   that adds `atlas.lyricsEnabled` or `deployment.managedControls`; the
   rollback note applies from the moment either is written.
8. **Mark the verify note folded — DONE 2026-09-18.** `~/Desktop/to-do/2026-09-06-loupe-lyrics-verify.md`
   is superseded by items 3–6 here and says so at the top.

## Diagnosing client behavior from the journal

`sudo journalctl -u 1-bit-bridge` logs every API request
(`msg=http … method=GET path=/v1/… status=NNN duration_ms=N bytes=N`) and is
the **ground truth for what an iOS client actually did and when** — device
screenshots and user recollection routinely mislead. The 2026-08-06
"Caching artwork ran for six hours" report was resolved entirely from
status histograms here (the answer: hundreds of `202 pending` retries for
permanently-imageless artists, fixed by the `no_image` terminal split).

Grep mechanics that cost time to learn:

- **`path=` carries NO query string** (slog logs `r.URL.Path`), so
  `/v1/manifest?since=…` appears as plain `path=/v1/manifest`. Grep plain
  paths — don't hunt for quoted query forms. journald only quotes paths
  containing special characters (scanner probes).
- **Public-deployment noise**: WARN 404s for `/`, `/.git/HEAD`, `/owa/…`,
  `/robots.txt` etc. are internet scanners, not the app. Filter to
  `path=/v1/` for client traffic.
- **Timestamps are UTC and the phone's timezone is NOT safe to assume** —
  anchor a user-reported timeline on distinctive request bursts (a manifest
  page run, an artwork fan-out), never on an assumed offset.
- Handy shape:
  `journalctl -u 1-bit-bridge --since "<ts>" --no-pager | grep msg=http | grep -E 'path=/v1/(artist-image|artwork)' | grep -oE 'status=[0-9]+' | sort | uniq -c`
- `/dlna/file/*` requests never appear here (TelemetryMiddleware, not the
  access logger) — absence of those lines is not evidence a renderer
  didn't fetch.

## A self-update the new version refuses (backlog B613)

From the release that carries B613, the updater asks a downloaded,
verified candidate whether it loads this bridge's settings before it swaps
anything: `<candidate> serve --validate-config --config <bridge.yaml>`, run
from beside the installed binary, which writes nothing. What each answer
does:

- **Refused** (exit 78): nothing is installed, by the console, `bridge
  update` or the auto-installer, and the running bridge is unchanged. The
  console's install answers 409 `config-refused` and names each refused line
  ("0.2.3 refuses this bridge's settings, so it was not installed: line 12:
  a whole number is written with a leading zero, …"); `bridge update` prints
  the same and the file to fix; the journal has one Warn
  `the new version refuses this bridge's settings; it was not installed`.
  `update-state.json` records `rejectedVersion`, `rejectedReason` and
  `rejectedConfigDigest`, and the Updates panel's "Held update" row shows the
  reason. The auto-installer holds that version (and older) back while the
  settings are unchanged; **fix the line, and it is tried again at the next
  poll**, as it is at once by "Install" or `bridge update`. A newer release
  is always tried. The digest covers `bridge.yaml`'s bytes and every
  `BRIDGE_` variable, so a unit's environment change counts too.
- **Predates the check** (a release without the flag): the auto-installer
  holds it back for good (`rejectedReason` says so) and installs the next
  release; "Install" or `bridge update` takes it, with a warning, and with
  no check.
- **No answer** (a timeout of 30 s, a crash, another code): nothing is
  installed and nothing recorded; the journal's Warn has the candidate's
  output; the next attempt asks again.

**An install an older updater made (0.2.1, 0.2.2) is rolled back at its first
start when the new version refuses the settings.** Its serve prints the
refusal, then, when the marker is a recent install of this version over
another and the backup beside the binary reports that other version, records
the new version as held back (the marker then shows `"rollbackStarted": true`
and no status), puts the backup back, and exits 75 for the service manager to
start the previous binary:
`updater: 0.2.3 refuses this bridge's settings, so the install is rolled back: 0.2.2 is back at /…/bridge and 0.2.3 is held back …`.
The settings are untouched: fix them, then update again. A start stopped
between the record and the rename finishes the rollback at the next start
whose settings are still refused (only on the same proof: recent, swapped,
the backup's version, no version recorded over it, so a record older than
6 h is left as it is). If the settings are fixed before that start, the new
version starts instead, and the rollback is over: since B660 its start puts
the install back on probation (the marker then shows `"status":
"installing"`, `.bak` kept) until a start of it confirms it (the B660
paragraph below; until B660 that start stamped it installed, and `.bak` was
removed at the start after). From the record on, the new version's store migrations
are vetoed (`"migrationVeto"` in the marker), and the veto outlives the
record, which the previous version's first start clears: a command of the
new version that would migrate the store (`bridge doctor`, `bridge scan`,
…), one still running from the new binary after the rollback included,
refuses its open (`open manifest store: … this version's store migrations
are vetoed: …`), while the previous version's own commands and starts are
not refused. A start of the new version's `bridge serve` on settings it
loads lifts the veto (`updater: … the veto of its store migrations that a
rollback left is lifted`), and so does a new install. A boot rollback, a
start that came up as another version than the one installed, vetoes the
installed version's migrations the same way before it puts `.bak` back.
The rollback, those commands and every start's housekeeping of the marker
take `<dataDir>/update-state.lock` in turn, so one waits up to 30 s for the
other (a stop ends a start's wait at once); leave that file where it is (it
is never removed, and only the lock on it means anything). A start's
housekeeping that cannot hold that lock leaves the marker and both binaries
as they are (`updater: not acting on the install marker at this start, …`)
for a later start.
**From the release that carries B692, the updater's own install and rollback
take that lock too**: `bridge update`, the console's Install and Roll back and
the auto-installer read and write the marker and swap the binary only while
they hold it, never through the download, and decide again under it, so a
`bridge update` beside a serve that installed the same release meanwhile
stops with `this release is already installed and waiting for a restart`
and swaps nothing. Where the lock cannot be held they refuse with nothing
written or swapped: another process holding it past 30 s (`… held the
install marker's lock for 30s (…): try again once it is done`; the console
answers 409 `marker-locked`), or a filesystem that gives no lock (the next
paragraph). **The console's Roll back is refused once the version it would
roll back from has opened the data dir**, which that version's start
records (`"dataDirOpenedBy"` in the marker; 409 `rollback-refused`, `… has
opened the data dir since the install, so its store may hold changes … does
not read`), so in practice the button works before the restart into the new
version and not after: past that, a downgrade is the operator's to make by
hand. **From the release that carries B707 the console does not offer it
then**: the Updates panel (Settings) hides Roll back and shows a
**Rollback** row, `unavailable`, with that reason, or, where the install
marker cannot be read, that whether a version other than the backup's
opened the data dir cannot be told; `POST /api/updates/rollback` still
answers 409 for any other caller. A rollback that goes on records the
version it rolls back from as held back, and vetoes its store migrations,
before it puts `.bak` back,
and until that rename has landed the marker says the rollback is under way
(`"rollbackStarted": true`): a rollback the process's end stops there is
finished by the next start, as a rollback done where `.bak` is back, or as
none where the version installed is still in place, whose start records
that it opened the data dir, after which no rollback restores over its
store (round 2 of B692) but the crash rollback of B660, which goes on over
that record and is refused once a migration of the store has begun (the
B660 paragraph below).
Where it does not act it says why on an `updater: not rolling back the
install of …` line (no backup, a backup of another version, a marker older
than 6 h or dated in the future, another process on the data dir or the
install marker's lock, the hold could not be recorded, or this version
already opened the data dir once, by a serve that got past its settings or
by any command whose store open migrated the database, `bridge doctor` and
`bridge manifest clear-missing` among them, whose store a rollback could
downgrade), and serve refuses as it always did. The previous binary
restored is the old code: a 0.2.1 or 0.2.2 shows only that the version "was
rolled back", reads the record's empty status as nothing to do, and holds
the version until a newer release, whatever the settings, so fixing them
does not release its hold (a known limit: `bridge update` installs it by
hand once they are fixed); a release with this round clears the install
from the record at its start and keeps the hold, which then follows the
settings' digest. To see what is recorded: `cat <dataDir>/update-state.json`.

**From the release that carries B705, the new version's first start takes up
its install however late it comes.** A `bridge update` with the service
stopped and a start the next day, or a crash between the swap and the
restart, brings the new version up more than 6 h after the marker was
written. Before B705 that start read the marker as abandoned and cleared it:
the install was never stamped installed, `.bak` was never removed, and the
record that the new version opened the data dir (`"dataDirOpenedBy"`) went
with the marker, so the console's Roll back then put `.bak` back over the
store the new version had just migrated. Now that start goes on with the
install as any start of the new version does, and keeps `"dataDirOpenedBy"`
(Roll back answers 409 `rollback-refused`). Until B660 it also confirmed the
install at once (`"status": "installed"`) and `.bak` was removed at the start
after; since B660 the install stays on probation until a start of it has
answered and stayed up (the next paragraph), and `.bak` is removed at the
start after that confirmation. A removal that
fails (Windows can fail one) leaves the marker as it is, with `updater: remove
.bak: …; the install marker is left as it is, for the next start to remove
it`, and the next start tries again. The 6 h limits above still stand: they
bound the rollbacks, the early one and the boot's, and a start of another
version past them clears the install without putting `.bak` back. That clear,
the one of an install that never reached its swap, and a boot rollback
refused because a version opened the data dir now keep that record beside
the hold (no status, `"dataDirOpenedBy"` and `"previousVersion"`), so a Roll
back of the `.bak` they leave stays refused until a new install, or `.bak`
removed by hand (since B707 the console does not offer it, and its Rollback
row says why).

**A release from before B705 (0.2.2 or older) put back by hand drops that
record.** Copied over the binary, such a release knows neither the record
nor B705: its start clears the install marker by its own rule (an install
older than 6 h as abandoned, one that never reached its swap as not
swapped), and every marker it writes drops `"dataDirOpenedBy"`, while `.bak`
can stay beside the binary. A newer version started by hand later over that
data dir then finds no record, and its console offers a Roll back that puts
`.bak` back over a store a newer version may have migrated. So before
starting a newer version by hand over a data dir such a release has run on,
remove `.bak` from beside the binary, or reach the newer version with
`bridge update`, whose install arms a fresh marker that its first start
records in again. To see what is recorded: `cat
<dataDir>/update-state.json` (`"dataDirOpenedBy"` beside
`"previousVersion"`).

**From the release that carries B660, an install counts as healthy only once
it has answered and stayed up.** Until B660 the new version's first start
stamped its install installed during its boot, before anything listened, and
the start after it removed `.bak`: under `Restart=always` a new version that
crashed after its boot had its backup deleted by its own second start, about
two seconds later. Now the install stays on probation (`"status": "installing"`, `.bak`
kept) until one start of it has answered as ready and then stayed up for 10
minutes, on the monotonic clock: ready is a connect to its API listener that
its own accept loop took, `GET /v1/health` answering 200 with its version
(asked inside the process, which logs one `path=/v1/health` access line a
round), and a read of its store. A scan, the library roots, enrichment, a TLS
handshake, the tailnet, the player and DLNA play no part, so a slow first
scan does not hold the confirmation back. The journal then says `updater: …
has answered as ready and stayed up for 10m0s, so its install is confirmed:
the backup of … is removed at the next start`, and the marker shows
`"status": "installed"`. A start that never answers as ready says so once
(`updater: … has not answered as ready within 10m0s of serving (…)`, the
missing answer in the brackets), records `"notReady": true`, and keeps
serving: not ready rolls nothing back. A start that has answered says so as it
does (`updater: this start of … has answered as ready (its API listener,
/v1/health and its store): its install is confirmed once it has stayed up for
10m0s`), the moment from which a stop takes its count back as it arrives (the
next bullet). The probe of a listener on the IPv6 wildcard (`[::]:7788`)
dials 127.0.0.1 and then ::1, and so does `bridge health`, so a bridge bound
IPv6-only beside another process on the port's IPv4 loopback is still
reached.
- **Each start of the new version counts itself** (`"failedStarts"`) before
  it writes anything, and takes its count back when it ends cleanly. A stop
  (`systemctl stop` or restart, `docker stop`, Ctrl-C, the SCM's Stop) or a
  restart request (the console's Restart, the auto-installer's) takes it back
  as soon as it arrives once the start has answered as ready, so a stop the
  service manager has to finish with SIGKILL (past systemd's
  `TimeoutStopSec`, launchd's `ExitTimeOut`) is taken back already, and a
  panic of serve's own in the teardown after it asks to count the start
  again: an `updater:` line says so where it was counted again or could
  not be, and there is none where the take-back's write never landed (the
  start still counted) (backlog B760). Before
  the start has
  answered, a stop takes it back only once its teardown has run: a version
  that hangs before it is ready, which the service manager stops and then
  kills, counts, and the third such start's successor tries the rollback
  below (by hand with real builds: three hung starts, each killed three
  seconds after its SIGTERM, then exit 75 and 0.2.3 back). A slow but
  healthy start killed in a slow teardown before it was ready is backlog
  B760's. Whether an end is a stop is asked of the stop itself
  once the teardown has run, so a stop followed at once by an error (a TLS
  pair that will not load) is a stop. An API or console address another
  process holds, one the host does not have (a static address not up yet
  after a reboot), a bind refused for a permission the previous binary would
  meet too (not where `.bak` carries file capabilities the new binary does
  not: below), and a close of the tailnet listener that serve itself began
  take it back after the teardown. A crash, a `kill -9` with no stop before
  it, an OOM kill, a power cut, a panic, an error exit (a store that will not
  open) and any other end of the tailnet listener, closed or not, stay
  counted (the journal's `tsnet listener: …` line says which). A take-back
  that cannot hold the marker's lock keeps asking for it until it lands or
  the stop's budget ends: 10 s from the stop's arrival for the teardown and
  the take-back together, inside the SCM's 15 s (the updater's wait for a
  service to stop), launchd's 20 s and systemd's 90 s, neither of which the
  plist or the unit changes, a take-back begun once a teardown longer than
  that has run asking for 2 s more, never past 14 s from the stop's arrival,
  and one with no answer says so and where to look (`updater: this start
  ended cleanly, and the take-back of its count … had no answer within 10s
  …; run bridge doctor, …`; backlog B760). Once one start has not ended cleanly,
  each start after it says how many came before it. A start that ends before
  it counts itself (its settings refused, say) is not counted: the early
  rollback above answers that case.
- **At three, the next start tries to put `.bak` back before it writes anything**,
  holding the data dir's lock and the marker's, where the marker shows the
  install reached its swap and names the previous version, no version but the
  new one opened the data dir, and no migration of the store began; `.bak`
  must report that previous version, and load the settings
  (`--validate-config`; a backup from before that check, 0.2.2 and older, is
  not put back: it cannot say whether it loads them, and the start records
  `the backup predates the settings check`). It records the new version as held back and its store migrations
  vetoed, puts `.bak` back and exits 75: `updater: 3 starts of … since its
  install did not end cleanly, so the install is rolled back: … is back at
  /…/bridge and … is held back from the auto-installer; exiting for the
  service manager to start …` (where nothing restarts it, run `bridge serve`
  again). The count has no clock: three starts the next week count as three.
- **Where it does not, it says why and goes on**: `updater: not rolling back
  the install of … after N starts of it that did not end cleanly: …; this
  start goes on, and counts itself`, with the reason in
  `"rollbackRefused"`. Every later start that does not end cleanly asks
  again, so a refusal that passes (a backup's settings check that did not
  answer) is no lasting one. **A migration of the store refuses it for
  good**: whatever first migrates the store after the update records
  `"storeMigratedBy"` before its first step, and a step that failed counts
  as begun, since the ladder's steps are not one transaction. While the
  install awaits its confirmation after a start that did not end cleanly,
  only serve's own start migrates it: every other command that would
  (`bridge scan`, `analyze`, `artwork`, `upscale`, `optimize`, `render`,
  `variants`, `manifest`, `library`, `enrichment`, `duplicates`) refuses,
  running no step (`this command does not migrate the store: the install of
  … awaits its confirmation, and N of its starts did not end cleanly: …`),
  `bridge restore` refuses a snapshot it would migrate before it writes
  anything, and `bridge doctor` runs none, says `N migrations pending` on its
  `store-migrations` line and leaves the checks that read the store. With no
  start before it that did not end cleanly (the one a running serve counts
  left out), a command migrates as before. A serve runs, for these
  questions, only where the marker's `"runningStart"` names a start whose own
  lock is held: `serve-start-<token>.lock` in the data dir, which a counted
  start takes before it writes its token with its count, holds while it runs
  and lets go as it returns, its token cleared, and which every question asks
  with a shared lock, so one question (a `bridge doctor` beside a `bridge
  scan`) cannot pass for the start to another; never `server.lock`, which
  `bridge reset-player`, `restore`, `manifest clear-missing` and `output dac
  bind` hold too, and never a killed start's, whose lock dies with it. The
  file a killed start leaves is removed by the next counted start (one left
  where 0.2.3 is put back is harmless). Past that the
  way back is the operator's: a snapshot from before the update
  (`bridge restore`) with `.bak`, by hand. This is the design's plainest
  cost: the ladder's top moved in 6 of the last 7 releases (0.1.7 23, 0.1.8
  26, 0.1.9 41, 0.2.0 44, 0.2.1 50, 0.2.2 60, 0.2.3 60), so an install of
  such a release whose starts crash after its first store open gets its
  backup kept and a report (`bridge doctor` fails, the Probation row says
  why), not a rollback.
- **What the backup finds**: nothing the new version wrote without a
  migration stops it starting. The tokens, the console's account and its
  tickets, the harvest state and the marker are JSON it reads, dropping a
  field it does not know at its next write; the player's DSD state or queue,
  where it does not know a field, turns its player off, never serve; rows
  extracted by a newer extractor are served as indexed until their file
  changes.
- **The auto-installer waits** from the first start of the new version
  while its install is unconfirmed, for at most 20 minutes of that process's
  uptime (each restart starts the 20 minutes again), where `.bak` is beside
  the binary and the marker would not refuse the crash rollback: no rollback
  of it refused, no migration begun, the swap reached, no other version over
  the data dir (the Updates panel's deferred reason: `… awaits its
  confirmation …`), so it does not replace `.bak` with a version not yet
  known to run. It asks neither the backup's version nor its settings check:
  those only the start that rolls back runs. A manual install (`bridge update`, the console's Install) is
  not held, and its `.bak` is the unconfirmed version. An automatic install
  over a release staged and not yet restarted makes that staged release
  `.bak` while the marker names the running one, and a crash rollback then
  refuses (`the backup is …, where the install replaced …`).
- **Where to look**: `bridge doctor`'s `install-probation` line (ok on
  probation, warn from one start that did not end cleanly, a serve running
  now not counted among them, fail at three, where the rollback was refused,
  or where a start did not answer as ready; it says the next start tries to
  put `.bak` back, if the backup can run these settings, or why it does not),
  its `store-migrations` line, the Updates panel's **Probation** row (graded
  on the starts before the one running), and `"failedStarts"`,
  `"storeMigratedBy"`, `"rollbackRefused"`, `"notReady"` and `"runningStart"`
  in `update-state.json`. On a filesystem that keeps no locks an install is
  counted but never confirmed and never rolled back (the next paragraph).
  On Windows the crash rollback renames the running exe aside as the boot
  rollback does (B202); that path has been checked by cross-compiling and by
  the rename's own test, not on a Windows service.
- **A binary given file capabilities** (`setcap cap_net_bind_service=+ep`,
  to bind a port below 1024 as the service user) keeps them across an update
  only where the updater may set them, run as root (`sudo bridge update`).
  The service user's auto-installer and the console's install cannot: the
  new binary's bind of that port is refused, and the start counts, since
  `.bak` still carries them (`updater: the backup beside this binary carries
  file capabilities this binary does not …`), so three such starts put `.bak`
  back. Run `setcap` on the new binary after such an update, or update with
  `sudo bridge update`. On an SELinux host whose policy labels the binary,
  run `restorecon` on it after an update. What else an update does not carry
  is backlog B760's.
- **The program's owner**: an update run as root gives the new program the
  owner and group of the one it replaces (backlog B1834); where it cannot, it
  leaves the old program in place and says what to do, unless only the change
  of owner is refused and everybody may run the program (mode 0755, say),
  which it installs with a warning in the log.

**A data dir whose filesystem cannot fsync a directory.** Linux's NFS and
CIFS/SMB clients treat a directory's fsync as a successful no-op, and its
FUSE turns a filesystem's unimplemented FSYNCDIR into success, so those
data dirs see nothing new. A filesystem that answers the fsync with EINVAL,
ENOTSUP or EOPNOTSUPP (a FUSE daemon or a network filesystem on another
kernel, a filesystem with no directory fsync) is taken as one that cannot:
the journal says so once a process (`the data dir's filesystem cannot fsync
a directory …`, with the errno), nothing is refused, and the marker's
writes there are atomic but not durable: a power cut soon after an update
can bring back the marker as it was before its last write, and with it a
rollback past what the new version's first start wrote. Any other failure
of that fsync (EIO, ENOSPC, EDQUOT, a permission or read-only error) or of
the data dir's open or close fails the marker's write (`sync the data dir
after writing the update marker: …`, or `… may not outlive a power loss: …`
at a start), and `bridge serve` does not start until the barrier answers.
**The barrier runs at every start**, whether an install is armed or not,
and at every store open that migrates, so the data dir must be readable as
well as writable by the service's user: one it can write and not read (mode
0300, say) refuses every start. To get past a barrier that fails, repair
the storage or its permissions (the data dir `rwx` for the service's user,
owned by it, its filesystem mounted read-write and healthy), or move the
data dir to storage that works (`dataDir` in bridge.yaml, or
`BRIDGE_DATA_DIR`, with the data dir's files moved with it). Don't remove
`<dataDir>/update-state.json` to get past it: the barrier is the data
dir's, so a start without the marker refuses the same way, and the marker
holds a rollback's record and the veto of a rolled-back version's store
migrations. On a filesystem that keeps no locks neither the early rollback
nor a start's housekeeping of the marker runs (said in the journal), and
since B692 neither `bridge update`, the console's Install and Roll back nor
the auto-installer installs or rolls back (`… the data dir's filesystem
keeps no locks …: stop the bridge and replace its binary by hand`): **on
such a mount, update with the service stopped**, the binary replaced by
hand. An install there is not stamped installed (confirmed, since B660) and
its `.bak` stays until the data dir is on a filesystem that keeps locks, its
starts are counted and never rolled back, and the rest goes on.

## A volume that is mounted after the bridge starts (backlog B651)

On a NAS reboot the service manager or Docker can start the bridge before a
USB, RAID or network volume is mounted, so a path on it is not there (a
directory on the volume), or reads as the bare mount point, empty. What the
bridge does about it:

- **A library root on that volume.** The scan spares every row under it, as
  it has since #74 and #289 (`root unreachable` or `suspected clean-empty
  mount failure` at Error, on every scan), and a loopback bridge still refuses
  to start over a root that is not there (exit 2). From the release that
  carries B651 the library watcher, when it is on, holds such a root rather
  than watch it: one Warn, `library root reads as a volume that is not
  mounted; the watcher does not watch it until it reads as it did`, with
  `reads=unreachable`, `unreadable`, `empty` (and `rows_in_db`) or
  `uncounted`. It looks at the root again 5 s later, then twice as long each
  time, 5 min at most, and once the root holds its library again it watches it
  (`library root reads as it did again; the watcher watches it`, Info) and
  scans it. A root the index holds nothing of (a fresh install) is watched as
  it is. From the release that carries B777, a mount over a watched root, or
  a linked root's link repointed, is found within 30 s and the folder at the
  root's path watched and scanned (`library root is another folder than the
  one its watch was added on …`, Info); before it, the mount hid that watch
  until the next restart, and the periodic scan still indexed the volume. A
  root that is there whose own watch the kernel will not add (the inotify
  watch limit spent: `watch limit reached …`, said once) is tried again 5 s
  later, then twice as long each time, 5 min at most, quietly, and is scanned
  once as its watch goes and again once it is watched again (`library root's
  own watch could be added again …`, Info); the periodic scan (6 h by
  default) covers it meanwhile. Raise `fs.inotify.max_user_watches` to end it.
- **The console's writes into that root.** From the release that carries
  B776, an upload (its start, a chunk, its commit) or a trash restore into a
  root that reads as a volume not mounted is refused, 409 `root_not_mounted`,
  in the words the watcher holds it with, and nothing is written to the bare
  mount point, whose content the scans would read as the root's and reap the
  volume's rows under; a write through a link in another root that leads
  there is refused too. Where the upload had begun, the page offers Try
  again, which commits the same upload, its finished files not sent again,
  once the volume is back; where its start was refused, nothing was begun and
  there is nothing to try again: Upload starts it once the volume is back. A
  root whose folder is not there at all, and that the index holds nothing of
  (a public bridge starts over one; a loopback bridge does not start), takes
  its first upload, which makes the folder; one the index holds tracks under
  is refused, nothing made. A root whose folder is there but that the index
  holds nothing of reads as it is, so an upload into its bare mount point is
  not refused, and the volume, once mounted, hides it (backlog B776, item 7):
  before the first upload into a root nothing has been indexed under, check
  that its volume is mounted.
- **The data dir on that volume.** From that release, serve keeps a record
  of the data dir it opened its database in, beside the config:
  `.bridge.yaml.datadir`. A start that finds that data dir holding
  neither `bridge.db` nor `server.lock` refuses before it makes or writes
  anything there (no new TLS pair, no empty token store): `serve: the data
  directory … held this bridge's database, and holds neither bridge.db nor
  server.lock now: …`, exit 1, and the service manager starts it again (the
  unit `bridge init` writes restarts it every 2 s; launchd and the Windows
  service's recovery do the same) until the volume is mounted. Since B727
  serve says it once: at the first start it refuses, again a day later, and
  at every start from a terminal (`bridge serve` by hand), keeping when it
  was said in a note beside the record, `.bridge.yaml.datadir.refused`; the
  first start after it that gets past the data dir's preparation and its
  lock removes the note and says how the refusal ended (Info): `the data
  directory serve refused while its volume was away holds its database or
  its lock file again: serve starts on it` where the volume is back, and
  `serve's refusal of a data directory whose volume was away no longer
  applies: serve starts on the data directory its config names` where
  `dataDir` was set to another directory or the record was removed. `bridge
  doctor`'s `data-dir` line fails the same state, and since B727 every other
  command that makes, opens or writes the data dir (scan, the render
  commands, analyze, variants, artwork, enrichment, duplicates, library,
  pair, token, admin, cert rotate, backup, restore, reset-player, manifest
  clear-missing, output dac bind, update, tsnet, init's rewrite) refuses it
  the same way, under its own name, and makes nothing there; the reads
  (doctor, status, logs, token list, cert info, update --check) still run.
  **A data dir moved on purpose**: set `dataDir` in bridge.yaml to where it
  is now (the record names the old place, so nothing is refused, and the
  next serve records the new one). **Removed on purpose**: remove
  `.bridge.yaml.datadir` beside the config and start again; removing it
  over a data dir that was moved would have the next command make an empty
  one at the old path. Removing `bridge.db*` alone (the local fixture's
  reset) still starts and makes a new database. A system unit can order the start after
  the mount instead (`RequiresMountsFor=<mount point>` in a drop-in); a user
  unit cannot, its manager not seeing the system's mount units.
  **From the release that carries B741 the data dir has an identity**: a
  random id serve writes into the data dir, `data-dir-id.json`, and into the
  record, the marker first. A start refuses a data dir the record names
  that holds `server.lock` or `bridge.db` and not that identity (`the data
  directory … holds server.lock but not the identity of the data directory
  this bridge served from (data-dir-id.json): …`: a start or a command made
  those in the bare mount point once, which B651 took for the data dir), one
  holding another data dir's identity (another volume mounted there), and a
  record or a marker that does not read (a record that is a link to nothing
  among them); each says how to go on, and the doctor and every command
  refuse the same. Leave `data-dir-id.json` where it is, and move it with the
  data dir. The marker is readable by everyone who can reach the data dir,
  and the record by its owner alone: run a command as the user the service
  runs as, since one run as another user that cannot read either refuses,
  saying so, and `bridge doctor` says the data dir is not checked and opens
  no database there. A data dir refused for holding no identity that is the
  one to serve from, its volume mounted: remove `.bridge.yaml.datadir` and
  start again, and serve takes it as its own. What stays open is backlog
  B813.
- **The variants directory on that volume.** Since B727 a render (the
  console's, a download's, the auto-optimize sweep's, `bridge upscale`,
  `optimize` and `render`) writes nothing into a variants directory that is
  not there, holds no rendition or cannot be read while the catalog records
  renditions in it, so the reapers, which skip a variants directory that
  reads that way, keep its rows. Serve says `pool: rendition output
  unavailable` (Warn, `output=variants`) once for the outage and `pool:
  rendition output available again` (Info) at the first render after it;
  the CLI refuses its batch once, `Not rendering: the variants directory
  (upscale.variantsDir) reads as a volume that is not mounted: …`, exit 1.
  Mount the volume; if its renditions were removed on purpose, `bridge
  upscale --gc --allow-mass-delete` drops their rows.
- **Docker.** A bind mount made before the host mounted the volume never sees
  the mount (Docker's default propagation, `rprivate`): for the life of that
  container the library root reads as the bare mount point, which the scan
  spares and the watcher holds, and nothing in the container can bring the
  volume in. Restart the container once the volume is mounted, or start it
  after the mount. The image keeps `bridge.yaml` and the data dir on one
  volume (`/data`), so the record is on it too and cannot catch a missing
  `/data`: keep `/data` on a named volume or the system disk; where it must be
  on the late volume, bind a directory on that volume with `--mount
  type=bind,src=…,dst=/data` (in compose, the long syntax with `bind:
  {create_host_path: false}`), which refuses to start the container while
  the source is not there, so the restart policy starts it once the volume is
  mounted. `-v` makes a missing source itself, root's,
  on the system disk, and the container then sees an empty `/data`.

## After a deploy: expect iOS syncs to quietly defer

**The v0.1.8 → v0.1.9 upgrade runs TWO one-time backfills, and they compound.**
`manifest.ExtractorVersion` did **not exist at v0.1.8** — it was introduced
within this release cycle (#586) and is now `4` — so the stamp reads 0 on every
pre-existing row and the first scan **re-extracts tags for the entire library**.
Independently, `analyze.WaveformSchemaVersion` moved **wf3 → wf7**, so every
analysed track is **re-decoded** to backfill the spectrum and the track-quality
scalars. Budget accordingly: the wf3→wf4 pass alone ran ~18 h at ~85 % CPU on
bridge.ars.md, and this one is wider. Two things make it survivable rather than
alarming: #606's version-stale diff-guard means re-extracted rows whose metadata
did not actually change are stamped WITHOUT an `indexed_at` bump, so the client
delta stays bounded; and no waveform sidecar is re-fetched (only the spectrum
and `bandwidthHz` are new on the wire). Expect the busy-defer below for the
duration, and don't read a long first scan on 0.1.9 as a regression.

**Also expect the served track count to DROP on 0.1.9** — `duplicates.filter`
defaults to `highest-quality`, and `/v1/health`'s `tracksIndexed` plus the
manifest's `total` now describe the served set. Nothing was deleted; the admin
Library → Duplicates page shows every group and its winner.


Restarting the service kicks off a **startup library scan** — minutes on a
warm, fully-enriched library (~10 min on the VPS's rclone/B2 mount), hours
only when an extractor/analysis backfill re-processes every track (the
2026-08-05 wf3→wf4 pass ran ~18 h at ~85 % CPU). While
`scanState.isScanning` is true, iOS **incremental** rescans silently no-op
by design (the busy-defer): the user sees "rescan finished in a second and
nothing changed", the journal shows zero `/v1/manifest` fetches. That is
the deferral working, not a bug — tell users to retry once
`/v1/health` shows `isScanning: false`.

Related support pattern: server-side row REMOVALS (dedup suppression,
deleted files) reach phones only via a **Full rescan** on the device —
incremental delta syncs never delete rows, so a track-count change the
server made will not appear from a plain Rescan no matter how many times
it runs.
