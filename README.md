# 1-bit-bridge

[![Latest release](https://img.shields.io/github/v/release/acoseac/1-bit-bridge?sort=semver&display_name=tag&label=release)](https://github.com/acoseac/1-bit-bridge/releases/latest)
[![License: FSL-1.1-MIT](https://img.shields.io/badge/license-FSL--1.1--MIT-blue)](LICENSE)
[![Go version](https://img.shields.io/github/go-mod/go-version/acoseac/1-bit-bridge)](go.mod)
[![iOS app on App Store](https://img.shields.io/badge/iOS%20app-1--bit%20on%20App%20Store-0A84FF?logo=apple&logoColor=white)](https://apps.apple.com/us/app/1-bit/id6762529497)

Companion server for the **[1-bit iOS music player](https://apps.apple.com/us/app/1-bit/id6762529497)** — bit-exact playback of your own music library, including DSD, from anywhere. The bridge runs on a home server (Windows / Linux / macOS / NAS) and exposes your library over HTTPS + bearer-token auth with a pre-built manifest endpoint, so the iOS app syncs its whole library in a single request instead of walking a slow SMB tree.

👉 **[1-bit.swiss/bridge](https://1-bit.swiss/bridge/)** for the landing page, setup walkthrough, feature reference, troubleshooting, and privacy policy.

## Why

1-bit's existing SMB transport is great on LAN but painful over Tailscale / similar overlays: SMB's chatty pread pattern multiplies every round-trip, and DERP-relayed connections can push latency past 3 seconds. 1-bit-bridge replaces SMB with an HTTP/2 protocol purpose-built for the app:

- **5 primitives** matching the iOS app's internal `SMBConnectionPool` API (`list`, `stat`, `readRange`, `download`, `downloadStreaming`), so the existing scanner + playback code paths are unchanged.
- **Pre-built library manifest** — the bridge keeps a SQLite-backed index; iOS fetches the full library (or a `?since=<mtime>` delta) in one call. Both scan phases (walk + enrich) are replaced by a single HTTP GET.
- **Bit-exact preserved** — the bridge delivers bytes; iOS still pre-caches the full DSF file before playback, protecting the Hugo 2 DoP lock. The bridge never transcodes.

## Status

**v0.2.4** — wire protocol stays at [`PROTOCOL.md`](PROTOCOL.md) v1 (additive only since v0.1.7). **The bridge's own player plays DSD**: on a Linux box with a USB DAC, its default `auto` plays DSD natively, as DoP or converted to PCM, or refuses it, decided rate by rate for the DAC, with no approval step on a fresh install; DSD512, mono or multichannel DSD and DST-compressed DFF are refused, and a converted rate reaches the DAC as PCM that isn't bit-exact. An upgrade from 0.2.3 carries its DSD settings over, as the release notes' "DSD after an upgrade" says. `GET /v1/outputs` publishes the bound DAC's DSD choice, and `PUT /v1/outputs/{id}/dsd` changes it. The web console's player bar can play to the bridge's own player, its Player page plays a test tone through the DAC, it works by touch on phones and tablets, and it can be opened on the home network as an explicit opt-in (`adminLANAddress`, which has no password: read the release notes' warning first). The bridge indexes WavPack and Monkey's Audio files and includes their tracks in its catalog only for an app that declares it plays them (`/v1/list` still lists the files). Snapshots are checked as they are taken and `bridge backup` prunes by `backup.keep`. An update counts as healthy once it has answered and stayed up for 10 minutes, and crashed starts before that can put the previous version back, until the database migration begins: the way back to 0.2.3 is then by hand. Enrichment, Deezer's artist photos and the update check can be switched off, and the embedded Tailscale node uploads no diagnostic logs unless allowed. **A one-line installer for Linux** (`curl -fsSL https://1-bit.swiss/install.sh | sh`) installs and upgrades the bridge as the user's own service, checked against the release's checksums. macOS binaries are Developer-ID-signed and Apple-notarized; Windows binaries are unsigned for now. See the [releases page](https://github.com/acoseac/1-bit-bridge/releases) for per-release notes.

## Install

**Linux, in one line** (moOde, Raspberry Pi OS, Volumio, Debian, Ubuntu and the rest; 64-bit, amd64 or arm64). Run it as the user the bridge should run as, not as root:

```sh
curl -fsSL https://1-bit.swiss/install.sh | sh
```

It downloads the release it came with (`https://github.com/acoseac/1-bit-bridge/releases/latest/download/install.sh` is the same script) with curl, which it needs, checks the archive's SHA-256 against the release's `checksums.txt`, installs the program as `~/.local/bin/bridge`, and runs `bridge init`, which offers your music folders, writes the settings and installs the per-user systemd service. It asks for `sudo` once, and says why first: to turn on lingering (`loginctl enable-linger`), so the service keeps running after you log out and starts at boot. It finishes with how to pair your phone: the console through an SSH tunnel, or `bridge pair` in the terminal. Run it again later and it upgrades the bridge through `bridge update`, which checks your paired devices first and keeps the previous program for a rollback. A box with anything else of the bridge on it (a `~/.local/bin/bridge` no service of yours runs, settings without a service, drop-ins left for a service that is not there, a system service, a service with drop-ins that set its program or its environment, or a change to its unit your service manager has not reloaded) is refused with nothing changed, and told what to run instead.

Options go after `sh -s --`, for example `curl -fsSL https://1-bit.swiss/install.sh | sh -s -- --library /mnt/USB`: `--library PATH` (the music folder; without a terminal to ask, the installer needs it), `--version X.Y.Z` (a new install of that release), `--no-init` (a new install of the program only), `--uninstall` (prints the commands that remove the bridge, and changes nothing; your music is never among them) and `--help`, which lists the exit codes too.

To read it before you run it:

```sh
curl -fsSL https://1-bit.swiss/install.sh -o install.sh
less install.sh
sh install.sh
```

**The bridge's own player and the `audio` group (Linux).** The player (off until you turn it on, on the console's Player page) opens the DAC's node under `/dev/snd`, which the `audio` group owns. A desktop login opens it through its seat's ACL; the bridge's service, which lingering keeps running with nobody at the seat, opens it only when the bridge's user is in that group. When the box has a DAC node and your user is not in its group, the installer says so and prints the two commands below with your user's name, uid and the node's group filled in; it runs neither (adding a user to a group is root's). By hand, as the user the bridge runs as (each asks sudo for root):

```sh
id -nG "$USER"                                  # the account's groups: is audio among them?
sudo usermod -aG audio "$USER"                  # if not
sudo systemctl restart user@"$(id -u)".service  # or reboot
```

The restart is the user's service manager's, `user@<uid>.service`: a lingering manager keeps the groups it started with, and so does every service it runs, so restarting the bridge's own service is not enough, and logging in again does not restart it. Restarting it avoids a reboot, but it stops every service of yours, a desktop or terminal session under it included: run it from another administrative session (in a root shell, put the user's name and uid in place of `"$USER"` and `$(id -u)`). The bridge's service starts again with it. That a lingering manager keeps its groups, and that root's restart of it gives its services the new ones, is read from systemd, not tried on a box. If your user is in the group and you joined it since you logged in, the restart alone is needed. `bridge doctor`'s `player-dac` line, and the console's Diagnostics page, say whether the bridge may open the DAC's node and why not, and the Player page names the cause when a play was refused for it.

**By hand, any platform:** grab a pre-built binary from the [releases page](https://github.com/acoseac/1-bit-bridge/releases) — no Go toolchain required. Pick your OS + arch, then run `bridge init`.

**macOS / Linux:**

```sh
tar -xzf 1-bit-bridge_*_macos_arm64.tar.gz   # or linux_amd64 / linux_arm64 / macos_amd64
./bridge init
```

Writes config + TLS cert under `~/Library/Application Support/1-bit-bridge/` (macOS) or `$XDG_CONFIG_HOME/1-bit-bridge/` (Linux), registers a launchd user agent / systemd user unit, opens the admin console.

**Windows** (PowerShell or File Explorer):

```powershell
# Unzip 1-bit-bridge_*_windows_amd64.zip (or _arm64)
bridge.exe init
```

Two install paths on Windows:

- **Startup-folder launcher (default)** — `bridge init`. Per-user, runs at logon, stops on logout. No admin required. Launcher lives at `%APPDATA%\Microsoft\Windows\Start Menu\Programs\Startup\com.acoseac.1-bit-bridge.cmd`; config under `%LOCALAPPDATA%\1-bit-bridge\`.
- **Windows Service (survives logout)** — `bridge init --service`, run from an **elevated PowerShell**. Installs an SCM service that starts at boot, runs as LocalSystem, logs to `%PROGRAMDATA%\1-bit-bridge\bridge.log`. Because the service runs as LocalSystem, point `--library` at a machine-wide path (e.g. `C:\Music`) rather than `%USERPROFILE%\Music`.

Uninstall: delete `com.acoseac.1-bit-bridge.cmd` from the Startup folder above (Startup launcher), or, from an admin shell, `sc.exe stop com.acoseac.1-bit-bridge` and then `sc.exe delete com.acoseac.1-bit-bridge` (Windows Service: `sc.exe` takes the service's name; Services lists it as `1-bit-bridge`).

### Preflight: `bridge doctor`

Before (or any time after) running `bridge init`, `bridge doctor` prints a punch list of what's wrong in your environment:

```
[ok]   platform            darwin/arm64
[ok]   config-dir          /Users/me/Library/Application Support/1-bit-bridge
[ok]   data-dir            /Users/me/Library/Application Support/1-bit-bridge/data is a directory
[ok]   tls-cert            present, expires in 312 days
[warn] tls-cert-sans       stale — 3 of 4 name(s) and 3 of 6 address(es) this bridge advertises are not in the certificate
  ↳ clients dialling nuc, nuc.local, nuc.tailnet.ts.net, 192.168.50.24, 100.64.0.24, fd7a:115c:a1e0::1 fail TLS
    hostname verification. Either the data directory was moved to a host this certificate was not minted on, or an
    endpoint was added since. Run `bridge cert rotate` and restart the bridge, then re-pair every paired device —
    a rotation changes the SHA-256 fingerprint iOS pinned at pairing.
[FAIL] port-api            :7788 in use
  ↳ another process owns this port; stop it or pick a different address in bridge.yaml
[ok]   port-admin          free (:7789)
[ok]   library-roots       1 root(s) reachable
[ok]   service-manager     launchctl available
[ok]   browser-opener      open
```

`bridge init` runs doctor automatically and bails on `fail` (use `--skip-doctor` to override — not recommended). The `port-api` and `port-admin` lines also try the IP address your settings name (a host name is not looked up), so a port that another program already uses there normally shows up here and not when the bridge starts.

**Admin console** — [http://127.0.0.1:7789/](http://127.0.0.1:7789/). Add/remove library folders, pair iOS devices (QR + copy-buttons), revoke tokens, view scan state + stats, and run the preflight checks + read operational counters from the **Diagnostics** page. Loopback-only, no auth — anyone on the machine already has filesystem access to the token store. (For internet-exposed deployments, see `bridge init --public` in [the public-deployment docs](https://1-bit.swiss/bridge/features/#public-mode) — that profile binds the admin console to a routable interface and adds a single-user password login.)

**Pairing an iOS device**: on the Devices page, click _Pair new device_, give it a name, optionally edit the bridge URL (defaults to `https://<hostname>.local:7788`), then generate the token. The modal shows a QR encoding an `onebit://pair?...` URL — scan it in the 1-bit app (2.2 or later; earlier versions read only `bridge://` links), or copy the URL/token/fingerprint fields manually.

**Metrics** — the admin listener also serves Prometheus text at [http://127.0.0.1:7789/metrics](http://127.0.0.1:7789/metrics): SQLite lock waits, enrichment cache hit rates, conversion-job durations, log-event counts. Always on, and loopback-only like the rest of the console; on a public-mode bridge a signed-in session reads it, and a scraper needs its address in `metrics.allowCidrs` and a direct connection (loopback is not implied there, since a proxy on the same host connects from it too). The Diagnostics page shows the current values; point a scraper at `/metrics` if you want history.

## Playlists and favorites in the web player

The console's web player plays your library in the browser, or on the bridge's own player where there is one. Every song on the page of an album, a playlist or a mix, and on the Favorites page, has a **⋯** button at the end of its row, and so do the songs that a search finds. The button opens the song's menu:

- **Add to this browser's queue**, or **Add to the bridge's queue**, whichever output is chosen in the player bar. If that output can't play the song, the menu says why.
- **Add to playlist…** puts the song at the end of one of your playlists or into a new one. A song that is in the playlist already is not added again. The menu makes no second playlist of a name, because the app tells playlists apart by their names. It offers to add to the one that has the name instead.
- **Add to favorites**, or **Remove from favorites**. A favorite has a heart after its title.
- **Download**, the song's file as it is.

An album's page has a heart for the album beside **Add to queue**, and an **Add to playlist…** button. That button adds the songs the page shows. If the album comes from two sources and you have chosen one of them, it adds the songs of that source alone. A line above the player bar says what each of these did.

These are the playlists and favorites of the 1-bit app. A change made here reaches a phone the next time the app syncs with the bridge, and everything else in them stays as it is. To take songs out of a playlist or to change their order, use the app. A demo bridge offers neither playlists nor favorites here.

## Backup and restore

`bridge backup` captures the bridge identity and library state while it runs.
Stop the service before `bridge restore`. When moving to another box, stop
the source too: two boxes running one identity at once are unsupported.
Prefer the newest snapshot; see the [backup guide](docs/backup.md).

## The bridge's files inside a library root

`bridge init`, `bridge doctor` (and the console's Diagnostics page) and the bridge's log warn when `bridge.yaml` or the data directory (`dataDir`) is inside one of your library roots, or is one. A library root is often a network share or a USB disk, and while one stops answering, every bridge command that reads what is inside it waits on it, `bridge serve`, `bridge doctor` and `bridge status` among them. The warning changes nothing. The bridge's own data directory is never served as library content: inside a root it is left out, and a root that is the data directory serves nothing.

On a managed bridge, one whose `bridge.yaml` lists `deployment.managedControls` (`deployment.managedSettings` alone does not make a bridge managed), `bridge doctor` and the console's Diagnostics page leave the warning out: whoever runs that bridge decides where its files live, and its reader has no shell on the machine to move them. `bridge init`, which keeps a managed bridge's `bridge.yaml` and never rewrites it, and the bridge's log still warn there.

The settings in `bridge.yaml` that name paths:

- `libraryRoots`
- `dataDir`
- `tlsCertPath` and `tlsKeyPath`
- `autocert.cacheDir`
- `upscale.variantsDir` and `upscale.tempDir`
- `upload.stagingDir`
- `upload.libraryLimitFile`
- `upload.receiverProofFile`
- `directMedia.libraryRoot`, `directMedia.stateDir`, `directMedia.metricsSocket` and `directMedia.signerSocket`, which a hosted bridge is given through their `BRIDGE_DIRECT_MEDIA_*` variables and never in the file

A relative one resolves against the folder that holds `bridge.yaml`, except in `upload.receiverProofFile`, which has to be absolute. A `BRIDGE_*` environment variable wins over the setting it names (`BRIDGE_DATA_DIR` over `dataDir`, `BRIDGE_LIBRARY_ROOTS` over `libraryRoots`), and a relative value it gives resolves beside `bridge.yaml` as well. The TLS pair is the exception: a custom `tlsCertPath` and `tlsKeyPath` are set together in `bridge.yaml` (one alone fails validation), and with neither key the pair is `server.crt` and `server.key` in the data directory in effect, which `BRIDGE_DATA_DIR` moves. `BRIDGE_TLS_CERT_PATH` and `BRIDGE_TLS_KEY_PATH` choose nothing: one that is set and not empty must name the path that pair gives, a relative value resolving beside `bridge.yaml` and the two compared as written, with no link followed, or `bridge serve` refuses to start and `bridge serve --validate-config` refuses the settings (exit 78), naming the variable. One that names it may stay.

The renditions directory (`upscale.variantsDir`, by default `transcoded` in the data directory) is for the files the bridge makes. Neither `upscale.variantsDir` nor `upscale.tempDir`, when set, can be a music folder or lie inside one. A clean-up of the renditions directory (`bridge upscale --gc` and its sister commands, or the background one) refuses to run while a library folder overlaps it, but it knows only the library folders the settings name. So move your own recordings out of the renditions directory before you take such a library folder out of `bridge.yaml`, whether or not the bridge still runs. From then on the commands can delete a recording there whose name looks like a rendition's, and so can the background clean-up, from the bridge's next start at the latest.

## Preparing uploads on another disk

The console's upload page sends a file in pieces. The bridge writes each piece, as it arrives, into a hidden folder inside the library folder (`.bridge-upload`), and at the end renames the finished file into its place. That is quick on a local disk. On a network share, a slow disk or a mounted object store, every piece is a slow write.

To prepare uploads on a faster disk instead, name a folder there in `bridge.yaml`, or in the `BRIDGE_UPLOAD_STAGING_DIR` variable, and restart the bridge:

```yaml
upload:
  stagingDir: /srv/bridge-uploads
```

The library's disk then gets each file once, at the end of the upload. The bridge copies it there under a temporary name, compares the bytes it writes with what was uploaded, waits until the disk says it has them, and renames the copy into its place. It does not read the copy back from that disk. Until the rename the library holds the old file, or none.

- **The end of an upload waits for that copy.** On a library that takes minutes per file, a proxy in front of the console may give up before the bridge answers. The bridge goes on and finishes, and the files appear after the scan that follows. Look there before you send them again.
- **A file that could not be added is kept.** The page says how many there are, names the first and says why. The files that went well are in the library by then. **Try again**, or choosing the same files again, adds only what is missing. Nothing is sent a second time, except a file whose copy in this folder was removed or changed, or one that was deleted or edited in the library in the meantime. Take no file out of this folder yourself: where the upload replaces files, an old one of exactly the same length then passes for the new one. The bridge keeps the upload until every file is in the library or you discard it, at most for a day after its last piece arrived (`upload.sessionTtlSeconds`).
- **The library keeps a mark of the upload.** When an upload begins, the bridge leaves a small file in the library's `.bridge-upload` folder, and at the end it copies nothing without it. If the mark is missing, the library's disk is not mounted, or that folder was cleared. Mount the disk and finish the upload, or discard the upload and start it again. The mark only shows what changed after the upload began, so before the first upload into a new, empty library, make sure its disk is mounted.
- **The folder stands apart.** It must not be, hold or lie inside a library folder, the data directory, or the folders of `upscale.variantsDir`, `upscale.tempDir` and `autocert.cacheDir`, and it must not be the top of a filesystem (`/`, `C:\`).
- **It has to be there at the start.** The bridge makes the folder where only its last part is missing. It does not start with a folder it cannot use, and it never goes back to the library's disk by itself. If the folder is on a disk of its own, mount that disk before the bridge starts.
- **Both disks need room** for the whole upload. Where one disk holds the folder and the library, it needs the room twice.
- **Finish or discard open uploads before you change the setting or take it out.** An upload begun in one folder is not looked for in another. One begun in the library before you set it is still found and finished.
- **Choose a folder the system does not empty at a restart**, or an interrupted upload cannot be carried on.
- **Going back to an older version:** a bridge from before this setting does not start with a `bridge.yaml` that holds it. Take it out first. The variable needs no such step.

## Limiting the size of a library you host

If you run a bridge for somebody else, you can set how many bytes their library may hold. Write the number into a file outside the library's folders, where no upload can replace it, name that file in `bridge.yaml`, or in the `BRIDGE_UPLOAD_LIBRARY_LIMIT_FILE` variable, and restart the bridge:

```yaml
upload:
  libraryLimitFile: /srv/bridge/library-limit
```

The file holds one whole number and nothing else, for example `500000000000` for 500 GB. An upload in the console that would take the library over it is refused before anything is sent, and the bridge asks again before it adds what was sent to the library.

- **What counts:** every file in the library's folders, all of them together, the trash and files the bridge does not list included. Uploads still on their way, the bridge's own data, what a link inside a library folder leads to and the system's own folders at the top of a disk, such as `lost+found`, do not count.
- **To change the number**, write a new file beside the old one and rename it over it. The next upload goes by it, without a restart. The file has to be the file itself: a link to one is refused. In a container, mount the folder that holds the file, since a file mounted by itself stays the old one after such a rename.
- **What people see:** "Your library is full. Free up space or remove something, then try again." If that comes at the end of an upload, nothing that was sent is lost: once there is room, **Try again** adds the files. Emptying the trash makes room at once.
- **The limit only pauses uploads.** It removes nothing, also where the number is below what the library holds already, and playback, downloads and files you copy into the folders yourself go on.
- **It is not to the byte.** What the library holds is counted from the disk and kept for two minutes, so files copied in by other means can be missed for that long. An upload that does not fit is always counted afresh.
- **Without a number, uploads wait.** While the file is missing or holds anything else, or a library folder cannot be read, the page says "The library can't take more files just now. Try again shortly." and the bridge's log says why.
- **Going back to an older version** is as for `upload.stagingDir` above.

## Signing in to 1-bit Cloud

A bridge at home can sign in to your account at 1-bit Cloud and copy your music to your library there. **A copy never changes or removes a file at home.** One page of the console does all of it, **1-bit Cloud**, below "Add music" in the menu: you sign in, choose what to copy, see how much that is and whether there is room, start the copy and follow it.

The page is there from the start: nothing has to be turned on for it. If you don't want it, turn it off in `bridge.yaml`, or with the `BRIDGE_CLOUD_COPY_ENABLED` variable (`false`), and restart the bridge:

```yaml
cloudCopy:
  enabled: false
```

- **It asks nobody before you do.** The bridge sends nothing to 1-bit Cloud (`https://cloud.1-bit.app`), and keeps no file about it, until somebody presses **Sign in** on that page. Until then, opening the page sends nothing. Once the bridge is signed in, opening the page or coming back to it asks 1-bit Cloud one thing: whether your permission still stands. A restart goes on with what was started, and starts nothing of its own.
- **Signing in:** the bridge tells the service its library's name and gets a short code, which the page shows. You approve the code in the 1-bit app, signed in to your account. The bridge then holds a permission that can only add music to that one library.
- **What a copy would take:** once signed in, choose everything, which means the bridge's library folders, or some albums, or some playlists, and press **See what would be copied**. The bridge lists the files, and asks your library in 1-bit Cloud by their names and sizes which of them it has and how much room there is. No music is sent yet. Whatever would stay behind is counted and named with its reason, for example two files with one name, a kind of file your library does not take, or a song that was not found on the disk.
- **Where something cannot be looked at, there is nothing to start.** If a library folder or a folder in it cannot be listed, for example because its disk is not connected, or if a file cannot be looked at, the bridge names the folder instead. A list that left music out without a word would look like one of everything. A file that is there but cannot be opened does not stop the bridge: it is counted and named, with the reason.
- **You see what the bridge found while it looked.** That does not promise that every byte can be read, or that nothing changes afterwards.
- **Copying** starts when you press the button below these figures, and takes what they count, nothing else. The bridge sends the files that it found not to be in your library yet, and no others. It does so by itself: you can close the page and look again later. It replaces nothing there: where your library has a file of the same name, that file stays. If a bridge sent it, its content is compared with your file's. If not, the bridge only says that it is there, and whether it has the same size.
- **What became of each file is counted and listed.** "Copied" means that your library has stored the content that this bridge read, and that your file had not changed by then. It comes with the time it was said, and is about that time. A library on remote storage can take minutes or hours to store a file for good: until then it counts as received, not as copied. A file whose size or modification time has changed since you chose it is not sent. Your library may have it as it was before, or not at all: choose again, and the bridge checks.
- **A copy waits and goes on by itself** while your library cannot be reached or is busy, and after a restart of the bridge. It pauses, and says why, where somebody has to do something: your library is full, for example, or the disk with a library folder is not connected. After a day without a step forward it pauses too. You can pause, resume and cancel it; a pause holds over a restart once the bridge shows the copy as paused. What was copied before a cancel stays in your library.
- **What you chose last, what it came to and the last copy are kept in `cloud-copy.db`** in the data directory until you sign out. What you chose no longer holds once you change the library folders or restore a backup: the bridge says so, and a copy of it stops. No backup holds any of this.
- **Signing out ends that permission** in your account, and a copy with it. While the service cannot be reached, the permission may still exist there: the bridge says so, and tries again until the service confirms that it is over. You can press **Forget this sign-in** instead. Then remove the bridge in your account yourself: the bridge keeps saying so, after a restart too, until you sign in again.
- **If you end the permission in your account instead**, the bridge finds out when somebody opens the page, or when it next asks your library for something. From then on it is signed out, and the page says why. Opening the page is enough for a sign-in made with this version or a later one. With an older sign-in the bridge finds out only when it next asks your library, until you sign out and in again.
- **Sign out before you turn this off**, or go back to an older version. The bridge then asks the service nothing, so a permission you leave behind stays in your account.
- **The permission is kept in `cloud-copy.json`** in the data directory, for the bridge's own user alone. It is the only copy of what can end the permission from here, so don't delete it while the bridge is signed in. No backup holds it: restoring one neither brings an old sign-in back nor changes the one that stands.
- **On Windows the file is less sure to survive a power cut:** the bridge can make sure there that the file has reached the disk, but not the folder that names it, so an older sign-in can come back. Look at it after a power cut, and sign out again if it is one you had ended.
- **Not on the home-network address.** The console asks for no password on `adminLANAddress`, so it refuses all of this there, and its menu has no such page. Open it on the bridge's own computer.
- **Not on every bridge.** Some can be a library in 1-bit Cloud themselves, and never offer any of this, whatever `bridge.yaml` or the variable says: a bridge that a service runs for you (anything in `deployment.managedControls`, `cloudCopyEnabled` in `deployment.managedSettings`, or direct media), one whose library is a copy of another bridge's, and one that takes [music from another bridge](#music-from-another-bridge). A demo bridge doesn't either. Where `deployment.managedSettings` lists other settings alone, it is off until you write `enabled: true`.
- **Going back to an older version:** a bridge from before 0.2.5 does not start with a `bridge.yaml` that holds `cloudCopy`, on or off. The bridge never writes that block by itself, so without one you go back as before. If you wrote it, take it out first. The variable needs no such step.

## Music from another bridge

If you run two bridges, one at home and one elsewhere, the second can take music that the first sends it, so that a library is copied from one to the other with no browser in between. This is the receiving half alone: **a bridge cannot send to another one of yours yet**, only to your library in 1-bit Cloud, as above.

It is off until you turn it on in the `bridge.yaml` of the bridge that receives, or there with `BRIDGE_UPLOAD_RECEIVER=true`. Turning it on or off takes a restart:

```yaml
upload:
  receiver: true
```

The sending bridge needs a token that can add music and do nothing else. Make it on the bridge that receives, with a word of your own for the permission and a name to know it by:

```sh
bridge pair --upload-only --grant home --name "The bridge at home"
```

The command prints the token once, as one line of JSON. Run it again with the same word, and the new token takes the old one's place. `bridge token list` and the console's Devices page show it, and `bridge token revoke --grant home` takes it away. None of this needs a restart.

Music goes into the first library folder. It does not matter whether the console's own uploads (`upload.enabled`) are on, and the same limits hold for both: the size of one file (`upload.maxFileBytes`), the space kept free (`upload.minFreeBytes`), and, both described above, the library's limit and the folder uploads are prepared in. A demo bridge takes no music.

- **Nothing you have is replaced.** A file that is there stays as it is, whatever was sent for its place. For that the library's storage has to be able to add a file without the risk of replacing one, which some network shares cannot do. The bridge tries it as an upload begins and refuses the upload there, before anything is sent. A mount of remote storage has a way of its own, described below.
- **Turn it on with the library's disk mounted.** The bridge cannot tell a disk that was never mounted from a new, empty library. A folder inside the library that is a mount of its own takes no files this way.
- **Where the library's folder is a mount of remote storage**, such as a cloud bucket, leave it off unless you also set `upload.receiverProofFile`. What the mount says it has written may not have reached the storage behind it, so without that setting the bridge could call a file stored that is not. [A library on mounted remote storage](#a-library-on-mounted-remote-storage) says what the setting needs.
- **What "stored" means:** the bridge received the file's bytes or read them itself, names their SHA-256, and had the file and every folder from its own up to the library's written through to the disk. Where the system has no way to do that for a folder (Windows), it covers the file alone. It is about the moment it was said, and about the bytes of that SHA-256: a file you have changed at home since is another file. On mounted remote storage it means something else, which the section below says.
- **What the bridge remembers** is in its library database: for each file that arrived, its path, size, modification time and SHA-256. It goes by the first three, so it does not see a program that changes a file and then puts size and time back. A backup carries it too, and after a restore, or once the library was moved to another disk under the same path with its files' times kept, the bridge believes it of the files it finds there, without reading them again.
- **Going back to an older version** is as for `upload.stagingDir` above.

### A library on mounted remote storage

The library's folder can be a mount of remote storage, a cloud bucket for example. Such a mount says that a file is written once it has the file itself, and uploads it afterwards. The bridge cannot see when that is done, so a program of yours has to tell it: one that asks the storage which files it holds, and writes the answer into a file, the proof. **The bridge comes with no such program.**

```yaml
upload:
  receiver: true
  stagingDir: /srv/bridge-uploads
  receiverProofFile: /srv/bridge-proof/proof.json
```

With `receiverProofFile` set, a file that arrives is `received`, and `stored` only once the proof names it. This needs:

- **Nothing but this bridge writes to the library**, neither through the mount nor at the storage. Such a mount cannot add a file without the risk of replacing one. So the bridge first puts an empty file in the place, marked as its own, and then moves the music over it. Whatever another program writes there at that moment could be lost.
- **`upload.stagingDir` on a disk of this machine**, where a file that was written is there to stay. The bridge keeps on it what it must not forget during an upload, and does not start without it.
- **Storage that keeps a file's modification time**, by which the bridge knows its files.
- **Your program**, run again and again, for the first folder of `libraryRoots`.
- **Right clocks**, on this machine and at the storage. If the storage's clock is behind, a file looks older than its upload and stays `received`. If it is ahead, an older file of the same name and size that was still at the storage could pass for the new one. Storage that gives its times in whole seconds is up to a second behind by that alone. A mount that waits a few seconds before it uploads a file makes up for it.

The bridge lists what waits in `unproven.json` in its data directory. Only the bridge's own user and root can read that file. The bridge writes it again when something in the list changes, or when the file is gone:

```json
{
  "schemaVersion": 1,
  "oldestReceivedAt": "2026-12-31T08:15:30.123456789Z",
  "files": [
    {"path": "Band/Album/01 Song.flac", "size": 31457280}
  ]
}
```

A path begins at the library's folder. The list holds the files that have waited longest, at most 5,000 of them and at most 3 MiB. If more wait, the others follow later, even if the storage never gets the first ones. While nothing waits, `files` is empty and `oldestReceivedAt` is left out.

Your program looks for these files at the storage and writes the proof:

```json
{
  "schemaVersion": 1,
  "listedAt": "2026-12-31T08:20:00Z",
  "files": [
    {"path": "Band/Album/01 Song.flac", "size": 31457280, "storedAt": "2026-12-31T08:17:02Z"}
  ]
}
```

- `listedAt` is when your program began to ask the storage. A file that the storage got later than that waits for the next proof.
- `storedAt` is when the storage got the file, by the storage's own clock. It is not the file's modification time.
- At most 5,000 files and 4 MiB. Each member stands there once, spelled as above, and no other does: anything else is no proof. Write the names in plain UTF-8: with `\u` escapes for the letters beyond ASCII a proof can be three times as large.
- Write a new file beside the old one and rename it over that, so that the bridge never reads half a proof. The bridge's user has to be able to read it.
- `receiverProofFile` is its absolute path, outside the library and not a link.

The bridge reads the proof once a minute. It takes one that is at most a day old and that was listed more than two minutes after the bridge started, or after another folder came first in `libraryRoots`: one from before that can be about another library. So nothing is confirmed in the first two minutes after a start, as long as the clocks agree. A file is stored if its path and size agree and the storage got it after the bridge had received it.

- **If files stay `received`**, look at your program and at its log first: does it run, and does it write new proofs? The bridge's log says why it does not take a proof, once for each reason. Then compare the two clocks. A proof whose `listedAt` is more than two minutes ahead of this machine's clock counts for nothing, and neither does any after it whose `listedAt` is not later still. So if your program's clock was far ahead once, put it right and start the bridge again.
- **What "stored" means here:** the storage held a file of that path and size when your program asked. The proof says nothing about the bytes in it. A file that is removed there later is no longer covered.
- **How much may wait** is `upload.receiverMaxBacklogBytes`, 20 GiB unless you set it. Beyond that the sending bridge has to wait as well.
- **A file that you delete while it waits** leaves its place taken for a day. An old copy of it at the storage could otherwise pass for the next upload.
- **A few names are refused**, because such storage could never confirm them: a path of more than 896 bytes, and names with some signs that a mount writes in place of others. [`PROTOCOL.md`](PROTOCOL.md) lists them under "Music from another bridge".
- **An upload that had begun before you set this** has to begin again if its parts lie inside the library. One whose parts lie in `upload.stagingDir` goes on.
- **If you take the setting out again**, the files that wait stay `received` until it is back, and so do files from an upload that began while it was set. Leave `upload.stagingDir` as it is meanwhile: the bridge keeps its notes on these files there, and without them it could call one stored too early.
- **Never start an older build of `main` on this data again.** One that takes music from another bridge and does not know `receiverProofFile` calls files stored that still wait for the storage. No release up to 0.2.4 takes such music.

Both settings are read at start-up, from `bridge.yaml` or from the variables `BRIDGE_UPLOAD_RECEIVER_PROOF_FILE` and `BRIDGE_UPLOAD_RECEIVER_MAX_BACKLOG_BYTES`, and the console shows neither. On a bridge that takes no music from another one, because `upload.receiver` is off or it is a demo, they do nothing and are not checked.

## Upgrading a bridge whose TLS pair a variable chose

If `BRIDGE_TLS_CERT_PATH` or `BRIDGE_TLS_KEY_PATH` chose the pair your bridge serves now, write both paths into `bridge.yaml` before you upgrade, or the new release refuses to start rather than serve another pair:

1. Before you edit `bridge.yaml`, record the fingerprint of the pair on disk: run the installed `bridge cert info --config <your bridge.yaml>` in the service's own environment, both TLS variables set as the service sets them. A fingerprint a device pinned is a check of it only where that device connects through an endpoint that serves this pair: a Tailscale name or a public domain can be served a certificate of its own.
2. Write both paths, `tlsCertPath` and `tlsKeyPath`, into the `bridge.yaml` the service reads.
3. As the service's user, with both variables unset, run `env -u BRIDGE_TLS_CERT_PATH -u BRIDGE_TLS_KEY_PATH bridge cert info --config <your bridge.yaml>`: it must print the fingerprint you recorded. Then check that this exact pair loads. On 0.2.1 and later, `env -u BRIDGE_TLS_CERT_PATH -u BRIDGE_TLS_KEY_PATH bridge doctor --config <your bridge.yaml>`, run as the service's user so that it reads the key, must say on its `tls-cert` line that the pair is `present`, with no `[FAIL]`: the line is ok for a pair that is absent too, and it passes over a key it cannot read. On 0.2.0, whose `tls-cert` looks only for `server.crt` and `server.key` in the data directory, check the two files read-only instead: `openssl x509 -in <cert> -noout -pubkey` and `openssl pkey -in <key> -pubout` must print the same public key, as Go's `tls.LoadX509KeyPair`, which `bridge serve` loads them with, requires. On every release, also read the key as the service's user, since `bridge serve` must and `cert info` reads only the certificate: on Linux and macOS, `cat '<key>' > /dev/null`, `<key>` the key's full path, must exit 0. On Windows, run this step in a new PowerShell session as the account the bridge runs as (the signed-in user for the Startup-folder launcher, LocalSystem for the Windows Service: an administrator's read does not show LocalSystem's), with `Remove-Item Env:BRIDGE_TLS_CERT_PATH, Env:BRIDGE_TLS_KEY_PATH -ErrorAction SilentlyContinue` in place of `env -u …`, and read the key with `[void][System.IO.File]::ReadAllBytes('<key>')`, which must finish without an error; don't add `> /dev/null` there, since PowerShell writes that to a file on the current drive. Don't run a newer release's full `bridge doctor` on the live data directory before you have a fresh snapshot: it opens, and may migrate, the library's database.
4. Check the new release in the environment the service runs in: its `bridge serve --validate-config --config <your bridge.yaml>` exits 0 for settings it takes, and 78 with a `config refused:` line naming a TLS variable that still names another path. From 0.2.3 on, `bridge update --config <your bridge.yaml>` makes this check itself, in the environment it runs in, so run it where the service's variables are set. The `bridge update` of 0.2.0 to 0.2.2 installs without it, and the new release can then refuse to start: run the check above yourself, with the new release's binary, before such an update.
5. Take a fresh snapshot once the paths are in the file. After restoring an older snapshot, make sure its `bridge.yaml` names the pair it restored before you start `bridge serve`.

## Updates

The bridge checks GitHub for a newer release, on by default: one request to
`https://api.github.com/repos/acoseac/1-bit-bridge/releases/latest` when it
starts and then once every check interval (6 h unless
`update.checkIntervalHours` says otherwise), naming the bridge's version and
nothing of your library. The console's Settings → Updates offers the install,
and `bridge update` does the same from a shell; auto-install
(`update.autoInstall`) is off unless you turn it on.

To turn the checks off, switch off **Check for updates** in Settings → Updates,
which applies at once; or set `update.checkEnabled: false` in `bridge.yaml`,
or `BRIDGE_UPDATE_CHECK_ENABLED=false` in the service's environment, either of
which takes effect when the service next starts. The variable, where it is
set, overrides the file and the console's switch at every start. Off, the
bridge asks GitHub nothing and installs nothing new: no check at its start or
on its schedule, no Check now, no Install, no `bridge update`, and no
automatic install (auto-install keeps its setting and waits). The update
status, the console's Roll back, a start's rollback of an install that
failed, and a new version's probation are never refused. Turned back on in
the console, the next check comes a full interval later; a bridge started
with them on checks at once.

`bridge update` reads the file and the variable when it starts, and again
before it installs, so an off saved in the console while it waits refuses
the install, unless `BRIDGE_UPDATE_CHECK_ENABLED` in the command's own
environment says on, which overrides the file; an off set only in the
service's environment (a systemd unit, a compose file) must be in your
shell's too for the command to see it. An off saved in the console while a
`bridge update` is swapping a new version in waits for the swap and is saved
once it is done. On the bridge's Windows service, which that swap stops
first, such an off is refused at once instead, saving nothing: turn the
checks off again once the bridge answers.

A release from before the switch refuses settings that write
`update.checkEnabled`: before rolling back to one, turn the checks on in the
console, which removes the key, and while a new version is on probation over
such a release the console refuses an off. To keep the checks off there,
leave the key out of `bridge.yaml`, set `BRIDGE_UPDATE_CHECK_ENABLED=false`
in the service's environment and restart the service; that release ignores
the variable, so it checks for updates again once it runs. The full
behaviour is in [`PROTOCOL.md`](PROTOCOL.md#updates).

## Build from source

Requires Go 1.27.5+.

```sh
make build          # builds ./bin/bridge for the host OS
make build-all      # cross-compiles darwin/linux/windows × amd64/arm64 into dist/
make test           # unit tests
```

For a local release dry-run: `goreleaser release --snapshot --clean`.

## Contributing

PRs welcome. See [`CONTRIBUTING.md`](CONTRIBUTING.md) for the branch / PR conventions, the pre-push checklist, and the **mirror-PR rule** that applies whenever a change touches the wire protocol shared with the [1-bit iOS app](https://github.com/acoseac/1-bit).

## Security

Found a vulnerability? Please report privately via GitHub's [Security Advisories](https://github.com/acoseac/1-bit-bridge/security/advisories/new) — see [`SECURITY.md`](SECURITY.md) for scope, response SLA, and what to include in your report.

## Tailscale modes

The bridge offers three Tailscale integration modes via the `tailscale.mode` key in `bridge.yaml`:

- **`cli`** *(default)* — shells out to the host's installed `tailscale` binary for status detection and Let's Encrypt cert provisioning on `*.ts.net` connections. Requires Tailscale to be installed and running on the host. The bridge checks with Tailscale once a day, and when Tailscale isn't ready, as right after a reboot, it asks again within minutes. After you rename the machine or the tailnet in Tailscale, the bridge asks for a certificate for the new name at its next daily check, or at once with "Re-mint cert" in Settings. You still have to sign in to Tailscale and turn on MagicDNS and HTTPS certificates for your tailnet; if you install Tailscale or turn on the certificates while the bridge runs, restart the bridge or wait for its next daily check.
- **`tsnet`** — embeds a tailnet node directly in the bridge process via `tailscale.com/tsnet`. No Tailscale binary required; LE cert is renewed in-process. Authenticate with `bridge tsnet auth` on first run, or set `tailscale.authKey` for unattended deployments.
  The bridge keeps trying until the node is up: internet that comes back late needs no restart, and while the bridge waits for a sign-in, the latest login link in its log can be used.
- **`disabled`** — turns off both the CLI auto-pilot and the embedded tsnet node. Use this for LAN-only deployments. The admin tile renders a one-line explanation so operators who flipped to `disabled` accidentally can recover.

A change to `cli` or `tsnet`, and any change made in `bridge.yaml` itself, takes a bridge restart. `disabled` picked in the console's Settings stops the `cli` auto-pilot at once; the embedded node of `tsnet` mode is turned off only at the next restart, so until then the bridge may stay reachable through it, and the admin tile says `Off after a restart`. The admin tile shows the current Tailscale state and any errors from the active path.

In `tsnet` mode, what leaves the bridge for Tailscale is what any Tailscale client sends: the node's registration, keys and name and a description of the host to Tailscale's coordination server, traffic through Tailscale's DERP relays when peers cannot connect directly, and, once it serves HTTPS, the requests for its `*.ts.net` certificate. **Tailscale's diagnostic logs are not uploaded unless you allow them**: the bridge sets `TS_NO_LOGS_NO_SUPPORT=true` for the node unless `tailscale.uploadDiagnosticLogs: true` is in `bridge.yaml` (or ticked in Settings, Networking), which also keeps network flow logs off. A `BRIDGE_TAILSCALE_UPLOAD_DIAGNOSTIC_LOGS` set to `true` or `false` takes precedence over the key, as every `BRIDGE_` variable does over `bridge.yaml`; empty or unset, the key decides. The switch takes effect when the bridge's process restarts: once the bridge has run its node with the switch off, the uploads stay off until that process exits, so quit the bridge, its menu included, and launch it again, or restart its service (stopping it and choosing Start now in the menu runs it in the same process, and so does the start `bridge init` offers). A stop of the bridge that gives up waiting for its node's start, with the switch on, turns the uploads off until that process exits too: no new upload starts after it, and the admin tile says so. A `TS_NO_LOGS_NO_SUPPORT=true` in the bridge's own environment keeps the uploads off even with the key set. Where the switch is on and the uploads are off all the same, the admin tile says what holds them off. A tailnet whose policy requires those logs refuses a node without them; the admin tile then says what to change. Checked with a release-shaped build whose TCP connections were confined to the port of a local proxy (by port, not by address) that records every request and refuses it ([`scripts/tsnet-uploads`](scripts/tsnet-uploads/README.md)): without the key, and with the key but that variable set, it asked for Tailscale's log host in none of three 60-second runs, nor in a 60-second run on the data dir an earlier build had left with logs waiting, which that build asked to send within a second; with the key it asked in every run, about two seconds after starting. Before going back to a version from before this setting, remove `tailscale.uploadDiagnosticLogs` from `bridge.yaml`: an older bridge refuses the key at load, whatever its value, and does not start; it also uploads Tailscale's diagnostic logs unless `TS_NO_LOGS_NO_SUPPORT=true` is in its environment.

The node's name is `tailscale.hostname` when set. Otherwise a node already registered keeps the name it has (a library rename no longer renames it, so its MagicDNS name stays what paired devices know), and a new node registers as `1-bit-bridge` (Tailscale adds a suffix if another node has that name). After `bridge tsnet logout` the next start is a new node. A state file that holds nothing (`tailscaled.state` empty, or white space alone, as a truncation leaves it), which Tailscale will not start from, stops the node before it is built, whatever `tailscale.hostname` says, with the bridge's own explanation on serve's output, from `bridge tsnet auth` and `status`, and on the admin tile: put back a copy of the file to keep the node, or move the file aside and restart the bridge to start it as a new device, which authenticates again; the bridge moves and replaces nothing itself. A backup does not carry the node's state (`<dataDir>/tailscale`): a restore leaves the node on that box as it was, name included, and on a box without that state the node is new and authenticates again.

## Manual run (without `bridge init`)

For anyone who wants to skip the service install or run the bridge out of an arbitrary directory:

```sh
./bridge init --no-service --yes --library /path/to/music --dir ./bridge-data
./bridge serve --config ./bridge-data/bridge.yaml
```

Whole-number values in `bridge.yaml` must not have a leading zero. For example,
`output.loopbackPort: 08080`, which loaded as 8080 at revision `a6393b1e`, now
refuses to load. Write `8080` for decimal, or use an explicit `0o` prefix if you
mean octal. The error names the line to fix. This also applies to counts and
intervals; `0`, `30.0`, `3e1` and explicit-base numbers remain accepted. In
`output.player`, a refused value disables the player and is preserved on save.
`bridge init` writes numbers without leading zeros; when rewriting an existing
file, it warns and drops an offending output setting while keeping valid neighbours.

## Protocol

See [`PROTOCOL.md`](PROTOCOL.md). Every client endpoint is prefixed `/v1/`. The admin console (`/`, `/api/*`, `/static/*`) lives on a separate listener, loopback alone unless its operator also opens it on the home network (`adminLANAddress`, with no login), and is **not** part of the wire protocol — iOS never talks to it.

## License

[FSL-1.1-MIT](LICENSE) — the Functional Source License, with an automatic MIT future grant. In plain language (the [`LICENSE`](LICENSE) text governs):

- **Self-hosting stays free, for everyone.** Running the bridge for your own library, personal and internal use, modification, and redistribution are all permitted — nothing changes for operators.
- The restricted use is a **Competing Use** as defined in the license: making the bridge available to others in a commercial product or service that substitutes for it (or for a product or service offered with it), or that offers substantially similar functionality — for example shipping it as another app's companion server, or selling it as a hosted service.
- **Each version automatically becomes available under MIT on the second anniversary of the date that version is made available** (the Future License grant).
- Releases up to and including **v0.1.9** were published under MIT and remain MIT.

The wire protocol documentation ([`PROTOCOL.md`](PROTOCOL.md)) remains public.
