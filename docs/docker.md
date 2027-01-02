# Running 1-bit-bridge in Docker

Homelab / NAS deployments (Unraid, TrueNAS, Synology) tend to
prefer Docker containers over the launchd / systemd / SCM
service-manager paths the `bridge init` flow installs. This
document shows the canonical layout — single-root and multi-root —
and explains the env-var overrides the bridge honours at runtime
so a YAML rewrite isn't required to retarget a containerised
deployment.

> **Status:** Dockerfile and env overrides are first-class
> supported. As of **v0.1.7** a pre-built multi-arch image
> (`linux/amd64` + `linux/arm64`) is published to the GitHub
> Container Registry for every release — building from source
> (below) stays supported for local hacking.

## Quickstart

The repo root ships a ready-to-run [`compose.yaml`](../compose.yaml) and an
[`.env.example`](../.env.example). Since **v0.1.8** the container
**auto-initialises on first boot** (it writes a default `bridge.yaml` if one
doesn't exist yet), so there's no separate `bridge init` step.

```sh
git clone https://github.com/acoseac/1-bit-bridge.git
cd 1-bit-bridge
cp .env.example .env            # optional — point BRIDGE_LIBRARY_HOST_PATH at your music
docker compose up -d
docker compose logs -f          # watch the first scan
```

That's it — the bridge scans your library, writes its state into the
`bridge-state` named volume, and `docker ps` shows a health status once it's
up. Pair iOS against `https://<host>:7788` with the fingerprint from
`docker exec 1-bit-bridge bridge cert info`.

**Two things that trip people up:**

- **Your library must be readable by the container user (UID 100).** The
  bridge runs as a non-root user; if the library bind-mount is owned by
  someone else and isn't world-readable, the scan logs `library root
  unreadable …` and indexes **0 tracks**. Fix it host-side —
  `chmod -R a+rX /path/to/music`, `chown` it to UID 100, or add
  `user: "0:0"` to run the container as root. The `:ro` mount is never
  written to.
- **Use a named volume for `/data`** (the shipped `compose.yaml` does), not a
  host bind-mount. A bind-mount like `./data:/data` is created root-owned, so
  the non-root process can't write its config/DB/cert into it; a named volume
  inherits the image's writable `/data`.
- **Give the container a fixed hostname, and name the address the phone
  dials.** Docker's default hostname is 12 hex digits of the container id
  and changes when the container is recreated. The shipped `compose.yaml`
  sets `hostname: 1-bit-bridge`. Set `BRIDGE_CUSTOM_ENDPOINTS` to
  `https://<host>:7788`, where `<host>` is this machine's address and
  `7788` is the published port. An empty value leaves a list already
  stored in `bridge.yaml` unchanged. While `/.dockerenv` is present, the
  bridge leaves that generated hostname and `172.17.0.0/16` out of
  `/v1/health` and out of the pairing QR. With no custom endpoint, the
  devices page and `bridge doctor` say to set `BRIDGE_CUSTOM_ENDPOINTS`.
  A phone already paired from a QR that used the container id keeps that
  saved address until the share is edited or the phone is paired again.

Not cloning the repo? Here is the committed `compose.yaml` to drop next to an
`.env` of your own (Compose auto-loads a sibling `.env` for the `${…}` values):

```yaml
services:
  bridge:
    image: ghcr.io/acoseac/1-bit-bridge:latest
    container_name: 1-bit-bridge
    hostname: 1-bit-bridge
    restart: unless-stopped
    ports:
      - "7788:7788/tcp"
      - "7788:7788/udp"        # HTTP/3 — omit and the bridge falls back to HTTP/2
    volumes:
      - "${BRIDGE_LIBRARY_HOST_PATH:-./music}:/library:ro"
      - "bridge-state:/data"
    environment:
      BRIDGE_LIBRARY_ROOTS: "${BRIDGE_LIBRARY_ROOTS:-/library}"
      BRIDGE_LIBRARY_NAME: "${BRIDGE_LIBRARY_NAME:-1-bit Library}"
      BRIDGE_UPSCALE_ENABLED: "${BRIDGE_UPSCALE_ENABLED:-false}"
      BRIDGE_ANALYSIS_ENABLED: "${BRIDGE_ANALYSIS_ENABLED:-false}"
      BRIDGE_DISABLE_HTTP3: "${BRIDGE_DISABLE_HTTP3:-false}"
      TZ: "${TZ:-UTC}"
      # https://<host>:7788 — this machine's address and the published port.
      # Empty leaves a list already stored in bridge.yaml unchanged.
      BRIDGE_CUSTOM_ENDPOINTS: "${BRIDGE_CUSTOM_ENDPOINTS:-}"
volumes:
  bridge-state:
```

Prefer plain `docker run`, want to create the config explicitly, or running
public-mode? See [First-time setup](#first-time-setup) and
[Public mode](#public-mode-internet-exposed) below.

## Pull the published image

```sh
docker pull ghcr.io/acoseac/1-bit-bridge:latest      # newest release
docker pull ghcr.io/acoseac/1-bit-bridge:0.1.7       # a specific version
```

The image is public — no `docker login` needed to pull. It runs as a
non-root `bridge` user, exposes `7788`, and keeps all state under the
`/data` volume (see [First-time setup](#first-time-setup) below). Tags:
`latest`, the full `MAJOR.MINOR.PATCH` (e.g. `0.1.7`), and the
`MAJOR.MINOR` series (e.g. `0.1`).

## Build it yourself

The Dockerfile needs **BuildKit**, which the `docker` CLI reaches through the
**buildx** plugin, so build with `docker buildx`:

```sh
git clone https://github.com/acoseac/1-bit-bridge.git
cd 1-bit-bridge
docker buildx build --load -t 1-bit-bridge:dev .
```

`make docker` runs the same build after checking that the plugin is installed.

Docker Desktop ships the plugin, and Docker's own install instructions for
Engine (`docker-ce`) install it alongside, so a plain `docker build` already
uses it there. Distribution packages often leave it out: Ubuntu's `docker.io`
only *suggests* `docker-buildx`, and Debian's doesn't mention it at all, so
neither installs the plugin by default. Without it, `docker build` falls back
to Docker's deprecated legacy builder, which stops at the builder stage:

```text
failed to parse platform this-Dockerfile-requires-BuildKit--build-with-docker-buildx: "this-Dockerfile-requires-BuildKit--build-with-docker-buildx": unknown operating system or architecture: invalid argument
```

Install the plugin, then build again. `docker buildx version` confirms that the
CLI finds it.

| Docker installed from | Install buildx with |
|---|---|
| Ubuntu's own `docker.io` (22.04 and later), or Debian's (13 "trixie" and later) | `sudo apt install docker-buildx` |
| Docker's apt repository (`docker-ce`) | `sudo apt install docker-buildx-plugin` |
| Docker's dnf repository (`docker-ce`) | `sudo dnf install docker-buildx-plugin` |
| Fedora's own `moby-engine` | `sudo dnf install docker-buildx` |
| Arch Linux | `sudo pacman -S docker-buildx` |
| Alpine | `sudo apk add docker-cli-buildx` |

Anywhere else, download the binary for your platform from the
[buildx releases](https://github.com/docker/buildx/releases), rename it to
`docker-buildx`, make it executable, and put it in `~/.docker/cli-plugins/` (for
your user only; `sudo docker` runs as root, which looks in root's home instead)
or `/usr/local/lib/docker/cli-plugins/` (for every user).

Setting `DOCKER_BUILDKIT=1` is no substitute: without the plugin, Docker
refuses with `BuildKit is enabled but the buildx component is missing or
broken`.

`docker compose build` (the commented-out `build: .` in the shipped
`compose.yaml`) still gets through without the plugin today. Compose 2.40 warns
that buildx isn't installed and falls back to its internal builder. Don't rely
on it: upstream has deprecated that builder, and an installed buildx older than
0.17 makes Compose refuse outright. Install the plugin.

The Dockerfile is deliberately not built to get past the legacy builder. Its
builder stage is pinned to the platform of the machine doing the build
(`FROM --platform=$BUILDPLATFORM`), so Go cross-compiles for each target
instead of running the whole toolchain under QEMU. Only BuildKit supplies
`$BUILDPLATFORM`. A fallback that let the legacy builder through would be a
second build path that nothing tests, for a builder Docker has deprecated, so
the build fails and names what it needs instead.

Multi-arch builds (linux/amd64 + linux/arm64, e.g. an image for Apple Silicon
hosts) use the same plugin:
`docker buildx build --platform=linux/amd64,linux/arm64 -t 1-bit-bridge:dev .`
Add `--push` with a registry tag to publish the result, or `--load` to keep it
locally. `--load` needs the containerd image store, which Docker Desktop and
Docker Engine 29 and later use by default. Go cross-compiles natively for each
target, but the small runtime stage (`apk add` and the user setup) still runs
*as* each target arch. Docker Desktop emulates the other arch out of the box. On
a Linux host where that stage fails with `exec format error`, register QEMU once
with `docker run --privileged --rm tonistiigi/binfmt --install all` (see Docker's
[multi-platform guide](https://docs.docker.com/build/building/multi-platform/)).

## First-time setup

The [Quickstart](#quickstart) auto-init path handles the common case with no
setup step. Create the config explicitly instead when you want public mode, a
hand-tuned YAML, or to see the pairing fingerprint printed up front:

### Option A: one-shot `bridge init` inside the container

```sh
docker run --rm -it \
    --hostname 1-bit-bridge \
    -v 1-bit-bridge-state:/data \
    -v ~/music:/library:ro \
    1-bit-bridge:dev \
    init --yes --no-service \
         --dir /data \
         --library /library \
         --name "Living Room Library"
```

This writes `/data/bridge.yaml`, mints a TLS cert at
`/data/server.crt` / `/data/server.key`, and exits without
installing a service unit (containers don't need launchd /
systemd).

### Option B: pre-supply bridge.yaml on the host

Drop a hand-written `bridge.yaml` into your `/data` volume before
the first `docker run`. Minimum viable config:

```yaml
libraryRoots:
  - /library
listenAddress: ":7788"
adminAddress: "127.0.0.1:7789"
dataDir: /data
libraryName: "Living Room Library"
```

The bridge will still mint a TLS cert on first run if one isn't
present.

Whole-number values in `bridge.yaml` must not have a leading zero. For example,
`output.loopbackPort: 08080`, which loaded as 8080 at revision `a6393b1e`, now
refuses to load. Write `8080` for decimal, or use an explicit `0o` prefix if you
mean octal. The error names the line to fix. This also applies to counts and
intervals; `0`, `30.0`, `3e1` and explicit-base numbers remain accepted. In
`output.player`, a refused value disables the player and is preserved on save.
`bridge init` writes numbers without leading zeros; when rewriting an existing
file, it warns and drops an offending output setting while keeping valid neighbours.

## Where state lives (`/data`)

Everything the bridge writes — `bridge.yaml`, the SQLite manifest DB, the TLS
cert/key, the ACME cache (public mode), and the artwork cache — lives under the
`/data` volume, so a container restart or image upgrade keeps your pairings,
tokens, and enrichment.

One wrinkle worth knowing: the **auto-init** path (the default
`--init-if-missing` CMD) writes a config with a *relative* `dataDir: data`,
which resolves relative to the config at `/data/bridge.yaml` — so state actually
nests one level down under **`/data/data/…`** (e.g. `/data/data/bridge.db`).
`bridge init --dir /data` does the same. It's harmless — it's all inside the
`/data` volume and fully persisted — just don't be surprised the DB isn't at
`/data/bridge.db`. The shipped `compose.yaml` deliberately does **not** set
`BRIDGE_DATA_DIR`, so the layout stays fixed and independent of env. Setting
`BRIDGE_DATA_DIR=/data` would flatten it to `/data/…`, but then keep that env
var set on every start — removing it later points the bridge back at the old
nested location and it would look "empty."

## Running

The plain `docker run` form (the [Quickstart](#quickstart) uses compose). The
image's default command carries `--init-if-missing`, so this auto-inits on
first run too — a pre-supplied or `bridge init`-generated config is used as-is
if present:

```sh
docker run -d \
    --name 1-bit-bridge \
    --hostname 1-bit-bridge \
    --restart unless-stopped \
    -p 7788:7788/tcp \
    -p 7788:7788/udp \
    -v ~/music:/library:ro \
    -v 1-bit-bridge-state:/data \
    1-bit-bridge:dev
```

**Note:** Both TCP and UDP must be published for the API port (7788) to support HTTP/3 upgrades. If you omit the `/udp` mapping, the bridge will fall back to HTTP/2.

**`--restart unless-stopped` is load-bearing, not hygiene.** The admin
console's Restart action (and an operator-triggered update install)
stops the process and relies on the supervisor to relaunch it: it exits
with status 75, where a stop exits 0. Docker's default policy (`no`)
leaves the container permanently stopped after either of those; images
up to v0.2.0 exited 0 there, which `on-failure` ignores too.
`unless-stopped` relaunches any exit while still honouring an explicit
`docker stop`. The shipped `compose.yaml` already sets it.

iOS devices pair against `https://<host>:7788` with the
fingerprint shown by `docker exec 1-bit-bridge bridge cert info`
(or via the admin console — see below).

### Publishing the DLNA port

If you turn on the DLNA MediaServer (`dlna.enabled`, port 7790), publish its
port on the host's LAN address:

```sh
-p <LAN IP>:7790:7790/tcp
```

The bridge serves DLNA only on the LAN addresses of the interfaces it sees.
With a published port, Docker hands the container each connection on the
container's own address, so it cannot tell where a connection came from: a
plain `-p 7790:7790` makes DLNA reachable wherever the host's port is, the
host's tailnet included. On Linux with `--network host` the bridge sees the
host's interfaces and refuses a tailnet address itself.

Binding the port to the LAN address stops a connection to the host's tailnet
address, not one routed onto the LAN: if the host forwards tailnet traffic to
its LAN (a Tailscale subnet router advertising that LAN, or IP forwarding with
a route to it), a tailnet peer reaches `<LAN IP>:7790`, and Docker hands the
container that connection like any other. To keep DLNA to the LAN in that
setup, don't advertise the LAN as a subnet route, or restrict tailnet access to
port 7790 with Tailscale ACLs or the host's firewall.

## Environment overrides

The bridge picks up these env vars at startup, **after** loading
`bridge.yaml`. Env wins over YAML; YAML wins over hardcoded
defaults. Empty / unset env = no change.

The admin console shows a setting a variable sets with the variable's
value, and a save in the console keeps `bridge.yaml`'s own value for it
unless you change that setting there: a change made in the console is
saved, and the variable sets the setting again at the next start.

| Variable | YAML field | Notes |
|---|---|---|
| `BRIDGE_LISTEN_ADDRESS` | `listenAddress` | Main HTTPS bind, e.g. `:7788`. |
| `BRIDGE_ADMIN_ADDRESS` | `adminAddress` | Loopback admin console (default `127.0.0.1:7789`). **Must stay a loopback host in loopback mode** — a non-loopback value (e.g. `0.0.0.0:7789`) fails validation and the bridge **refuses to start**, since the admin API is unauthenticated in loopback mode. Public mode (which password-protects the console) allows non-loopback binds. For browser access see [Admin console access](#admin-console-access). |
| `BRIDGE_ADMIN_LAN_ADDRESS` | `adminLANAddress` | Also opens the console on this box's home-network IP address (a private IPv4 address, or an IPv6 unique local address), at `adminAddress`'s port, **with no password and over plain HTTP**, to the devices on that address's own network. Unset by default; public mode refuses it. In a container it needs host networking and a host kernel of 5.7 or later: see [On the home network](#on-the-home-network). Unlike the key in `bridge.yaml`, the variable costs no rollback: 0.2.3 and earlier ignore it. |
| `BRIDGE_DATA_DIR` | `dataDir` | Persistent volume path inside the container. See [Where state lives](#where-state-lives-data) before overriding. |
| `BRIDGE_LIBRARY_NAME` | `libraryName` | Display name for the library. |
| `BRIDGE_DISABLE_HTTP3` | `disableHttp3` | Set to `true` to bypass UDP listeners. |
| `BRIDGE_LIBRARY_ROOTS` | `libraryRoots` | Colon-separated list. Example: `/library:/library2`. |
| `BRIDGE_UPSCALE_ENABLED` | `upscale.enabled` | `true`/`false`. Enables offline PCM upscaling + CarPlay-optimize. Uses the bundled audio toolchain — see [Audio features](#audio-features-upscale--analysis). |
| `BRIDGE_UPSCALE_MIN_FREE_BYTES` | `upscale.minFreeBytes` | How many bytes every conversion leaves free on the disk of the copies and on the one of its temporary files (`/tmp`, unless `upscale.tempDir` names another folder), 1073741824 (1 GiB) when unset. One that would leave less is refused. |
| `BRIDGE_ANALYSIS_ENABLED` | `analysis.enabled` | `true`/`false`. Enables waveform / loudness / key-tempo analysis. Same toolchain. |
| `BRIDGE_FINGERPRINT_ENABLED` | `fingerprint.enabled` | `true`/`false`. Enables the acoustic-fingerprinting fallback for tracks whose tags are too poor to match on text. Needs the two AcoustID keys below as well. |
| `ACOUSTID_API_KEY` | `fingerprint.apiKey` | AcoustID application key, which names the program that asks. Free, from [acoustid.org/new-application](https://acoustid.org/new-application). Secret — keep it out of version control. |
| `ACOUSTID_USER_KEY` | `fingerprint.userKey` | Your AcoustID user key, which names you. Free: sign in and copy it from [acoustid.org/api-key](https://acoustid.org/api-key). From 1 January 2027 AcoustID refuses a lookup without one. Secret — keep it out of version control. |
| `BRIDGE_ENRICH_ENABLED` | `enrich.enabled` | On when unset or empty. Read as the YAML key is, in any case: `true`, `yes`, `on`, `y`, `t` or `1` is on; `false`, `no`, `off`, `n`, `f` or `0` is off, and so is any other value, with a warning naming the variable. Off stops the background enricher: no new request goes to MusicBrainz, the Cover Art Archive, Deezer, a mirror set below, or Atlas for a premium cover, the harvest's included, one already under way is cut off within a second, and acoustic fingerprinting stops with it. Covers, IDs and artist photos already fetched stay, and the bridge still serves them; what was waiting is enriched once it is on again. The rest of the Atlas harvest and its lyrics, the update check and certificate renewal are separate, and go on. The console's switch governs the running bridge; `bridge fingerprint`, run from a shell, reads the variable, or else the config (the one `--config` names, or the one at the default path), as it starts and once a second while it runs: it refuses a lookup while off, and stops within a second of being switched off, or of a config it read going away or no longer loading. |
| `BRIDGE_ENRICH_DEEZER_ENABLED` | `enrich.deezerEnabled` | Read as `BRIDGE_ENRICH_ENABLED` is, on when unset or empty. Off stops only the Deezer artist-photo lookups, which no mirror takes over. |
| `BRIDGE_UPDATE_CHECK_ENABLED` | `update.checkEnabled` | On when unset or empty, read as `BRIDGE_ENRICH_ENABLED` is (a value that reads as neither on nor off is off). On, the bridge sends one request to the GitHub releases API when it starts and then once every check interval (6 h by default), naming its version. Off, it asks GitHub nothing and installs nothing new, by hand or automatically (`update.autoInstall` keeps its setting and waits): the console's Check now and Install answer that update checks are off, and `bridge update` refuses; the update status, the console's Roll back and a start's rollback of an install that failed are never refused. A release from before the switch refuses settings that write `update.checkEnabled`, so while a new version is on probation over such a release the console's switch refuses an off; this variable, with the key out of `bridge.yaml`, keeps the checks off there, and the older release, which ignores it, checks again once it runs. The variable is read as the bridge starts, over `bridge.yaml` and over what the console's switch saved, so a change takes effect once the container is recreated with it (`docker compose up -d`); the console's switch (Settings → Updates) changes the running bridge at once, until its next start. `bridge update` reads this variable and `bridge.yaml` as the service does, when it starts and again before it installs, so run it where the variable is set: `docker exec <container> bridge update` inherits the container's environment, while a `bridge update` run anywhere else needs `BRIDGE_UPDATE_CHECK_ENABLED=false` in its own environment, or `update.checkEnabled: false` in the file, to refuse. |
| `BRIDGE_MUSICBRAINZ_BASE_URL` | `enrich.musicbrainzBaseURL` | Advanced. Point enrichment at a self-hosted Atlas metadata service instead of public MusicBrainz. Set together with the CoverArt override below. The Deezer artist-photo lookups still go to Deezer. |
| `BRIDGE_COVERART_BASE_URL` | `enrich.coverArtBaseURL` | Advanced. Cover-art source base URL; pair it with the MusicBrainz override above. |
| `BRIDGE_CLOUD_COPY_ENABLED` | `cloudCopy.enabled` | On when unset or empty, read as `BRIDGE_ENRICH_ENABLED` is (a value that reads as neither on nor off is off). On, the console has the page **1-bit Cloud**, which signs this bridge in to your account there, shows what a copy of its music would take, and copies it. The bridge asks `https://cloud.1-bit.app` nothing before somebody starts a sign-in on that page. Off, the page is gone and nothing of it runs. Some bridges never offer it, whatever this says: the bridge's [README](https://github.com/acoseac/1-bit-bridge#signing-in-to-1-bit-cloud) names them. The console does not offer it at `BRIDGE_ADMIN_LAN_ADDRESS`, where it asks for no password: open it through one of the other ways under [Admin console access](#admin-console-access). A change takes effect once the container is recreated with it (`docker compose up -d`). The permission is kept in the data directory and in no backup: keep that on its volume, and sign out before you turn this off or remove the volume, since the permission otherwise stays in the account. |
| `BRIDGE_UPLOAD_RECEIVER` | `upload.receiver` | `true`/`false`, off when unset. Lets another bridge copy music into the first library folder, with a token made by `docker exec <container> bridge pair --upload-only --grant <word> --name <name>`; so far a bridge sends music only to a library in 1-bit Cloud, to no other bridge of yours. The library has to be mounted writable: with the `:ro` mount of the shipped `compose.yaml` the bridge refuses every upload. Where the library is a mount of remote storage, leave it off unless the next variable is set (below). The bridge's [README](https://github.com/acoseac/1-bit-bridge#music-from-another-bridge) has the rest. |
| `BRIDGE_UPLOAD_RECEIVER_PROOF_FILE` | `upload.receiverProofFile` | For a library that is a mount of remote storage: the absolute path, in the container, of the file in which a program of yours says what that storage holds. Bind-mount the folder it lies in, not the file alone: a file mounted by itself stays the old one after your program has replaced it. It needs `BRIDGE_UPLOAD_STAGING_DIR` as well, on a local disk. The bridge's [README](https://github.com/acoseac/1-bit-bridge#a-library-on-mounted-remote-storage) says what the program has to write. |
| `BRIDGE_UPLOAD_RECEIVER_MAX_BACKLOG_BYTES` | `upload.receiverMaxBacklogBytes` | How many bytes from another bridge may wait for that program's word, 21474836480 (20 GiB) when unset. |

The `true`/`false` variables above are parsed with Go's `strconv.ParseBool`:
`true`/`false` (also `1`/`0`, `t`/`f`). A value it can't parse — `yes`,
`on` — is ignored, with a warning in the log naming the variable, leaving
the YAML/default in place. The two enrichment switches, the update check's
and the one of the page **1-bit Cloud** are the exception: they read as their
YAML keys do, and a value they cannot read turns them off, since an opt-out
misread as on would send what you asked it to stop.

`BRIDGE_TLS_CERT_PATH` and `BRIDGE_TLS_KEY_PATH` choose nothing: the TLS pair
is the one the mounted `bridge.yaml` names, `tlsCertPath` and `tlsKeyPath` set
together (one alone fails validation), or with neither key `server.crt` and
`server.key` in the data directory in effect, which `BRIDGE_DATA_DIR` moves. A
variable that is set and not empty must name that same path, a relative value
resolving beside `bridge.yaml` and the two compared as written, or the bridge
refuses to start and `bridge serve --validate-config` refuses the settings
(exit 78), naming the variable. One that names it may stay.

If either variable chose the pair the container serves now, write both paths
into the mounted `bridge.yaml` before you upgrade, or the new image refuses to
start rather than serve another pair:

1. Before you edit it, record the fingerprint of the pair on disk with the
   container's own environment:
   `docker exec <container> bridge cert info --config /data/bridge.yaml`. A
   fingerprint a device pinned is a check of it only where that device
   connects through an endpoint that serves this pair.
2. Write both paths, `tlsCertPath` and `tlsKeyPath`, into the mounted
   `bridge.yaml`.
3. Check the pair the file names with both variables emptied, as the image's
   `bridge` user, which reads the key:
   `docker exec -e BRIDGE_TLS_CERT_PATH= -e BRIDGE_TLS_KEY_PATH= <container> bridge cert info --config /data/bridge.yaml`
   must print the fingerprint you recorded, and on 0.2.1 and later images
   `docker exec -e BRIDGE_TLS_CERT_PATH= -e BRIDGE_TLS_KEY_PATH= <container> bridge doctor --config /data/bridge.yaml`
   must say on its `tls-cert` line that the pair is `present`, with no
   `[FAIL]` (the line is ok for a pair that is absent too, and passes over a
   key it cannot read). A 0.2.0 image's `tls-cert` looks only for the data
   directory's `server.crt` and `server.key`: copy the two files out with
   `docker cp` and check them read-only, where
   `openssl x509 -in <cert> -noout -pubkey` and
   `openssl pkey -in <key> -pubout` must print the same public key. On every
   image, also read the key as the container's user (`docker exec`'s
   default), since the bridge must and a `docker cp` copy is read by the
   daemon: `docker exec <container> dd "if=<key>" of=/dev/null`, `<key>` the
   key's full path inside the container (a relative `tlsKeyPath` resolves
   beside `/data/bridge.yaml`), must exit 0. The container discards the bytes
   itself, so no shell on the host handles the key. Don't run a newer image's
   full `bridge doctor` against the live `/data` before you have a fresh
   snapshot: it opens, and may migrate, the library's database.
4. Check the new image with the container's environment and mounts before you
   recreate the container: with the compose file naming the new image,
   `docker compose run --rm <service> serve --validate-config --config /data/bridge.yaml`
   (or `docker run --rm` with the same `-e` flags and `/data` volume) exits 0
   for settings it takes, and 78 with a `config refused:` line naming a TLS
   variable that still names another path.
5. Take a fresh snapshot once the paths are in the file; after restoring an
   older one, make sure its `bridge.yaml` names the pair it restored before
   serve starts.

Beyond the config-mapping vars above, the container also honours a few
non-config env vars: **`TS_AUTHKEY`** (Tailscale `tsnet` headless auth — see
[Tailscale (tsnet)](#tailscale-tsnet)), **`TZ`** (local timezone for the
auto-updater quiet-hours window), **`BRIDGE_DLNA_TRACE`** (`true` turns on
verbose DLNA request tracing for debugging), and
**`BRIDGE_TCP_LISTEN_PORTS`** (the only TCP ports the bridge may bind, for a
host that several services share: one to sixteen, such as `7788,7789`, or
`none`). With that last one set, the kernel keeps the bridge, and whatever it
starts, from binding any other TCP port; UDP and connections out stay as they
are. It needs Linux 6.7 or newer and, on most kernels, MPTCP off: the
kernel's rule doesn't see MPTCP there, and Go listens with it where it is on.
Set `net.mptcp.enabled=0` on the host. A container with a network of its own
has a switch of its own, so pass `--sysctl net.mptcp.enabled=0` to it
instead. A bridge that can't be held to its ports doesn't start, and says why
in one line.

### Why env overrides

Patching a YAML inside a baked image at runtime is doable but
ugly. Env overrides are the idiomatic container-config knob:
your `docker-compose.yml` or k8s `Deployment` spec can drive the
listen address / data dir / library mount points without ever
touching the YAML, and a `docker run -e BRIDGE_LIBRARY_ROOTS=...`
override on the CLI takes effect on the next start.

## docker-compose example (multi-root)

```yaml
# compose.yaml — bridge with two music libraries
services:
  bridge:
    image: ghcr.io/acoseac/1-bit-bridge:latest
    container_name: 1-bit-bridge
    hostname: 1-bit-bridge
    restart: unless-stopped
    ports:
      - "7788:7788/tcp"
      - "7788:7788/udp"
    volumes:
      - bridge-state:/data           # named volume — not a bind-mount (see the note above)
      - /mnt/nas/music:/library1:ro
      - /mnt/usb/music:/library2:ro
    environment:
      BRIDGE_LIBRARY_ROOTS: /library1:/library2
      BRIDGE_LIBRARY_NAME: "Multi-Drive Library"
      TZ: Europe/Berlin
volumes:
  bridge-state:
```

## Audio features (upscale + analysis + fingerprinting)

As of **v0.1.8** the image bundles the audio toolchain — `sox`,
`ffmpeg`, `ffprobe`, and `fpcalc` — so the optional **offline upscaling /
CarPlay-optimize**, **audio-analysis** (waveform, loudness,
key/tempo), and **acoustic fingerprinting** features work inside the
container. All are **off by default** and cost nothing until enabled. Bundling `ffmpeg` pushes the
image to roughly **260 MB** (it dominates the size) — the deliberate
trade for in-container audio processing. The same `ffmpeg` decodes the
**DSD → PCM renditions** (`upscale.dsdRender.enabled`, off by default):
the image build asserts that its ffmpeg carries all four `dsd_*` decoders
and `dst`, so a base-image change that dropped any of them fails the
build rather than the first render. Point `upscale.tempDir` at a local
volume if the variants directory is network-mounted — render scratch
(up to ~5 GB for an hour-long faithful render) must never land there.

> There's no on-the-fly transcoding: the bridge pre-converts to FLAC
> sidecars offline and serves them bit-exact, the same as any other
> file. See [PROTOCOL.md](../PROTOCOL.md).

**Fingerprinting needs two things beyond the toggle**, both free, from AcoustID:

- An **application key**, `ACOUSTID_API_KEY`, which names the program that asks.
  Register one at [acoustid.org/new-application](https://acoustid.org/new-application).
  The bridge ships no built-in key on purpose — a key embedded in an open-source
  binary is shared by every install, which is how it gets rate-limited and then
  revoked for everyone.
- Your own **user key**, `ACOUSTID_USER_KEY`, which names you. Sign in and copy
  yours from [acoustid.org/api-key](https://acoustid.org/api-key). From
  1 January 2027 AcoustID refuses a lookup without one.

Enabling the feature without an application key is not an error: the bridge
boots normally and disables it with one line in the log. Without a user key it
runs, and from that date AcoustID refuses its lookups. Run
`docker exec 1-bit-bridge bridge doctor --config /data/bridge.yaml` to see the
`fingerprint-toolchain` check say plainly which of the two is missing.

A container keeps the environment it was created with, so a variable you add or
change here needs the container recreated (`docker compose up -d`, or a new
`docker run`); a restart keeps the old value. A key saved in the console's
Settings applies at once, unless its variable is set: the variable wins.

### Enabling

Flip either feature on with an env var (idiomatic for containers):

```sh
docker run -d --name 1-bit-bridge --hostname 1-bit-bridge --restart unless-stopped \
    -p 7788:7788/tcp -p 7788:7788/udp \
    -v ~/music:/library:ro \
    -v 1-bit-bridge-state:/data \
    -e BRIDGE_UPSCALE_ENABLED=true \
    -e BRIDGE_ANALYSIS_ENABLED=true \
    ghcr.io/acoseac/1-bit-bridge:latest
```

Equivalently, set `upscale.enabled: true` / `analysis.enabled: true` in
`bridge.yaml`, or use the admin console's Settings toggle, which applies
at once. Env wins over YAML, so `-e BRIDGE_UPSCALE_ENABLED=false` is a
clean kill-switch over a YAML that has it on. Use `true` / `false` — a
value `strconv.ParseBool` can't decode (`yes`, `on`) is ignored, with a
warning in the log naming the variable, so a typo reads as "unchanged,"
not "off."

Verify the toolchain resolved:

```sh
docker exec 1-bit-bridge bridge doctor --config /data/bridge.yaml
```

Look at the **`audio-toolchain`** line — it reports `sox vX, FLAC
supported` when the toolchain is present (`docker exec` inherits the
container's `BRIDGE_*_ENABLED`, so the check runs rather than reporting
a no-op "not enabled"). The `port-api` / `port-admin` lines read **ok**,
`bound by our own bridge (pid 1)` (another PID if the container runs an
init, e.g. `docker run --init`): `bridge serve` records its PID in
`server.pid` under its data dir — `/data/data/server.pid` with the
auto-init config, see [Where state lives](#where-state-lives-data) — and
doctor uses `lsof` to confirm that PID is the one listening.

**The `--config` works on every image, and images up to v0.2.0 need
it.** Their `bridge doctor` looked for its config only under the
container user's `~/.config/1-bit-bridge/`, never at `/data/bridge.yaml`,
so without the flag it graded an install with no config at all:
`audio-toolchain` read "not enabled" whatever the env said, and
`port-api` / `port-admin` **FAILed** with "another process owns this
port" against the bridge's own listeners, since the data dir that holds
`server.pid` comes from the config. Later images read
`/data/bridge.yaml` from the container's working directory, as
`bridge status` and `bridge cert info` do. They also name the file they
graded on the report's `config-file` line, which FAILs if the file is
there but will not load.

### Variant storage (`variantsDir`)

Upscaled/optimized FLAC sidecars are written under
`upscale.variantsDir`, default `<dataDir>/transcoded` (inside the
`/data` volume). To keep them off the state volume, point it at a
dedicated volume. It **must be an absolute path and must not resolve
under any library root** — the bridge refuses to start otherwise.

That volume can be a FAT32 or exFAT drive. Such a drive refuses a `:`, a
`?` and a few other characters in a folder's name, and drops the dots at
its end. So the copies of an album in such a folder go to one with a
changed name, whatever the drive: `A:B` becomes `A_B~5a33e15d`. Your
music folders keep their names. Copies that an earlier version made stay
where they are and keep playing.

A song that an earlier version failed to convert three times in a row,
because of its folder's name, is left out of later runs for 30 days. To
convert it now, press **Retry failed transcodes** on the console's
**Library** page, which clears the failures of the whole library, then
**Generate hi-res** on the album.

**Permissions gotcha (non-root user):** the container runs as the
non-root system user `bridge` (UID 100 — the value the
[Troubleshooting](#troubleshooting) section cites; confirm with
`docker exec 1-bit-bridge id bridge`). A **separately-mounted**
`variantsDir` volume (or a host bind-mount used for `/data`) is created
`root:root` by Docker, and the `bridge` user then can't write sidecars
(`permission denied`). Pre-create the directory and `chown` it to that
UID/GID before starting:

```sh
mkdir -p ./transcoded && sudo chown 100:100 ./transcoded
# then: -v ./transcoded:/transcoded  and  upscale.variantsDir: /transcoded
```

The read-only library mount (`… :ro`) is immune — the bridge never
writes there.

### Worker counts on large / shared hosts

The bridge sizes its worker pools from `runtime.NumCPU()`
(`upscale.workers` = `min(NumCPU-1, 4)`; `analysis.workers` =
`max(1, NumCPU/2)`, uncapped). On a many-core or shared host a big
analysis run can spin up enough workers to saturate the box. For a
predictable bound, set `upscale.workers` / `analysis.workers`
explicitly in `bridge.yaml` — deterministic regardless of the
container's CPU-limit flavor. Docker `--cpus` / `--cpuset-cpus` are a
useful complementary throttle on top.

> Optional hygiene: `/tmp` can be a `tmpfs`, but conversions may need more
> room than it has. While sox writes a copy under `variantsDir`, it also
> keeps a scratch file in `/tmp`: about 460 MB for five minutes of stereo
> at 192 kHz, twice that at 384 kHz, for each worker. 1 GiB has to stay free
> there beside it (`upscale.minFreeBytes`), or the conversion is refused. A
> `tmpfs` with no size of its own holds at most half of the host's memory, so
> on a host with 2 GB nearly every conversion is refused. `upscale.tempDir`
> moves these files to another folder, which belongs on a local disk.
> Analysis keeps none: its decodes stream over stdout pipes.

## Admin console access

The admin console (default `127.0.0.1:7789` inside the container)
is unauthenticated — exposing it to the host port-forward layer
means anyone on the host can hit it. Two safer patterns, and a third
for a console the whole home network may use:

### On the home network

`BRIDGE_ADMIN_LAN_ADDRESS` (or `adminLANAddress`) opens the console on the
host's home-network address too, with no password: any device on that
network can then use it. The bridge holds that socket to the interface the
address is on, which a container sees only with host networking
(`network_mode: host`); without it the address is not on the container's
interfaces and the console says so and stays on loopback. The hold needs a
host kernel of 5.7 or later (or `CAP_NET_RAW`). Don't publish the port with
`-p` for it, and don't forward it on a router.

### `docker exec` for one-off ops

```sh
docker exec 1-bit-bridge bridge status
docker exec 1-bit-bridge bridge cert info
docker exec 1-bit-bridge bridge library add /library2
```

### SSH tunnel (remote operator)

Forward the console to the same port on your machine — the CSRF Origin
check compares the browser's Origin port to the admin listener's, so a
different local port (for example `-L 17789:127.0.0.1:7789` when 7789 is
already taken) makes every mutation answer `403` with JSON
`{"error":"cross_origin",…}` whose loopback-mode message names the admin
listener's host and port (an `[::1]` bind yields
`http://[::1]:7789` / `ssh -L 7789:[::1]:7789`; a `127.0.0.1` or
`localhost` bind keeps that host; an empty or unspecified host falls
back to `127.0.0.1`) and an equal-port example. Keep both ends equal:

```sh
ssh -L 7789:127.0.0.1:7789 user@bridge-host
# then open http://127.0.0.1:7789/
# IPv6-only admin listener: ssh -L 7789:[::1]:7789 … and open http://[::1]:7789/
```

### Reverse proxy with auth (advanced)

If you genuinely need the admin UI from a browser, run a reverse
proxy (Caddy / Traefik / nginx) with HTTP basic auth in front of
`http://127.0.0.1:7789` from inside the same Docker network. The
bridge's CSRF defenses still apply, but the loopback-only
binding inside the container is what stops anonymous LAN access.

The console answers only to a request whose `Host` names loopback
(`localhost`, `127.0.0.1`, `[::1]`, any port), so the proxy must send
that `Host` rather than the name the browser used, or every page is a
`421 Misdirected Request` saying so:

- **nginx**: `proxy_pass http://127.0.0.1:7789;` already sends
  `Host: 127.0.0.1:7789`. Leave out `proxy_set_header Host $host;`.
- **Caddy**: `reverse_proxy` forwards the browser's `Host` unless told
  otherwise, so add `header_up Host {upstream_hostport}` inside the
  `reverse_proxy` block.
- **Traefik**: set the service's `passHostHeader: false`.

## Public mode (internet-exposed)

By default the container runs in **loopback mode** — the iOS API on
`7788` and the admin console bound to `127.0.0.1:7789` with no
password. That's the right posture for a LAN / Tailscale deployment,
and everything above assumes it.

For a bridge intentionally exposed to the public internet, the bridge
has a **public mode** (`deployment.mode: public`) that adds a
single-user admin password and a Let's Encrypt certificate. Generate
the config once with `--public` — it prints the admin password a
single time, so capture it:

```sh
docker run --rm -it \
    --hostname 1-bit-bridge \
    -v 1-bit-bridge-state:/data \
    -v ~/music:/library:ro \
    1-bit-bridge:dev \
    init --public --yes --no-service \
         --dir /data --library /library \
         --domain bridge.example.com --email you@example.com
```

Public mode binds the API on `:443` (Let's Encrypt's TLS-ALPN-01
challenge validates only on TCP/443). The container runs as the
non-root `bridge` user, which can't bind a privileged port by default —
allow it with `--sysctl net.ipv4.ip_unprivileged_port_start=0`, and
publish `443` (TCP + UDP for HTTP/3):

```sh
docker run -d --name 1-bit-bridge --hostname 1-bit-bridge --restart unless-stopped \
    --sysctl net.ipv4.ip_unprivileged_port_start=0 \
    -p 443:443/tcp -p 443:443/udp \
    -v 1-bit-bridge-state:/data \
    -v ~/music:/library:ro \
    1-bit-bridge:dev
```

> Prefer not to bind a privileged port in-container? Init with
> `--listen-address :8443` instead, map `-p 443:8443/tcp -p 443:8443/udp`,
> and set `autocert.external443Mapping: true` in `bridge.yaml`. That
> opt-in tells the bridge a front door maps `WAN:443 → :8443` — which the
> public-mode config validation otherwise requires, since ACME only
> validates on 443.

The public domain must resolve to the host and TCP/443 must be
reachable for the certificate to issue. Rotate the admin password
later with `docker exec 1-bit-bridge bridge admin reset-password`.
Public mode also refuses to start the DLNA MediaServer (an
internet-facing host must not expose an unauthenticated browser).

> **Keep the ACME cache on the persistent volume.** The Let's Encrypt
> certificate and account key are cached at `<dataDir>/acme` (inside the
> `/data` volume). If that volume is ephemeral, or you wipe it, the bridge
> re-requests the cert on every start and hits Let's Encrypt's
> **duplicate-certificate rate limit — 5 per domain per week** — after which
> issuance fails for days. Back `/data` with a persistent named volume (as the
> compose below does); don't point it at a `tmpfs` or a throwaway bind-mount.

### docker-compose (public mode + audio, mirroring a tuned VPS)

This mirrors the posture of a tuned public VPS: public mode + Let's
Encrypt, HTTP/3 on, a read-only library, audio features enabled, and
variant storage on its own volume. Public mode itself (domain, ACME
email, admin password) lives in `bridge.yaml` — env vars are too flat
to express it — so `init --public` once (above), then let compose drive
the rest:

```yaml
# docker-compose.yml — internet-exposed bridge with audio features
services:
  bridge:
    image: ghcr.io/acoseac/1-bit-bridge:latest
    container_name: 1-bit-bridge
    hostname: 1-bit-bridge
    sysctls:
      # let the non-root user bind :443 for the ACME TLS-ALPN-01 challenge
      net.ipv4.ip_unprivileged_port_start: "0"
    ports:
      - "443:443/tcp"
      - "443:443/udp"          # HTTP/3 — omit and you silently drop to h2
    volumes:
      - 1-bit-bridge-state:/data  # the named volume `init --public` wrote to (above)
      - /mnt/music:/library:ro    # library, read-only
      - ./transcoded:/transcoded  # upscale sidecars; chown to the bridge UID (see above)
    environment:
      BRIDGE_UPSCALE_ENABLED: "true"
      BRIDGE_ANALYSIS_ENABLED: "true"
      TZ: Europe/Helsinki
    tmpfs:
      - /tmp
    # cpus: "2"                # optional throttle; also bound workers in bridge.yaml
    restart: unless-stopped
volumes:
  1-bit-bridge-state:
    external: true             # created by the `docker run … init --public` step above
```

A few knobs in the `init --public`-generated `bridge.yaml` echo the VPS
tuning:

```yaml
deployment:
  mode: public
autocert:
  enabled: true
  domain: bridge.example.com
  email: you@example.com
scanIntervalSec: 21600        # 6h (the default) — keep it high on a
                              # network/rclone-backed library to cut churn
upscale:
  enabled: true
  variantsDir: /transcoded    # matches the volume above; absolute, off /data
  # tempDir: /scratch         # sox's scratch, if /tmp is too small: a mounted
                              # local volume, chowned like the one above, not
                              # inside the library and not on a network mount
  workers: 2                  # deterministic bound (optional)
analysis:
  enabled: true
  workers: 2
artwork:
  cacheMaxBytes: 2147483648   # 2 GiB on-disk cover cap (optional, small disks);
                              # with one, no smaller cover is made ahead
```

**The QUIC UDP tuning is host-level, not a container setting.** The
socket-buffer sysctls that materially help HTTP/3 on lossy links —
`net.core.rmem_max` / `net.core.wmem_max = 7340032` and
`net.core.default_qdisc = fq` — are host-global (not namespaced), so a
container / compose `sysctls:` block can't set them (only `net.ipv4.*`
and a few others are allowed inside a container). Put them on the
host/VM:

```sh
# /etc/sysctl.d/999-bridge-quic.conf  — the 999- prefix matters: later
# drop-ins win, and some cloud images ship a 99-*.conf that would clobber
# a lower number. Apply with `sudo sysctl --system`, then VERIFY with
# `sysctl net.core.rmem_max` (the apply-time output can lie).
net.core.rmem_max = 7340032
net.core.wmem_max = 7340032
net.core.default_qdisc = fq
```

Mounting the library itself (e.g. an rclone/B2 FUSE mount) is a host
concern — mount it on the host and bind-mount the path in, as
`/mnt/music` above. Leave `BRIDGE_UPLOAD_RECEIVER` off on such a library
unless `BRIDGE_UPLOAD_RECEIVER_PROOF_FILE` is set: a file the mount says
it has written may not have reached the storage behind it, so without
that proof the bridge could tell another bridge that a file is stored
when it is not.

For the full security model — firewalling, the admin-console
exposure options, and the reverse-proxy variant (`--public --admin-tls-proxy`,
where TLS is terminated upstream and `--email` isn't needed) — see the
[Public-VPS deployment runbook](deployment/public-vps.md).

## Tailscale (tsnet)

Want the bridge reachable over your tailnet without exposing it to the LAN or
the public internet? The image supports Tailscale's **embedded userspace node**
(`tsnet`) — it joins the tailnet from inside the container with **no
`/dev/net/tun`, no `NET_ADMIN`, and no `--network host`**, so it needs no extra
Docker privileges.

Two things to know first:

- The runtime image ships **no `tailscale` CLI**, so the config's default
  `tailscale.mode: cli` (which shells out to a host `tailscaled`) is a silent
  no-op in a container — the LAN listener still serves, but no tailnet node
  comes up. Use **`tailscale.mode: tsnet`** instead.
- Set the mode in `bridge.yaml` (via `bridge init` or a hand-written file) or
  with `BRIDGE_TAILSCALE_MODE=tsnet`, and supply the auth key headlessly
  through the **`TS_AUTHKEY`** env var.

Minimal `bridge.yaml` (drop it into the `/data` volume, or generate with
`bridge init`):

```yaml
libraryRoots:
  - /library
listenAddress: ":7788"
adminAddress: "127.0.0.1:7789"
tailscale:
  mode: tsnet
  hostname: onebit-bridge      # optional: the node's name in your tailnet
  # uploadDiagnosticLogs: true # optional: let the node upload Tailscale's diagnostic logs
```

Then start with a Tailscale auth key (generate a reusable/ephemeral key at
`login.tailscale.com` → Settings → Keys):

```sh
docker run -d --name 1-bit-bridge --hostname 1-bit-bridge --restart unless-stopped \
    -e TS_AUTHKEY=tskey-auth-xxxxxxxxxxxxxxxxxx \
    -v 1-bit-bridge-state:/data \
    -v ~/music:/library:ro \
    ghcr.io/acoseac/1-bit-bridge:latest
```

Notes:

- The tailnet identity persists at `<dataDir>/tailscale` on the `/data`
  volume, so `TS_AUTHKEY` is only needed on the **first** start — later
  restarts reuse the saved node state.
- The bridge keeps trying until the node is up, however late the internet
  comes back, and while it waits for a sign-in, the latest login link in its
  log can be used.
- Without `tailscale.hostname`, a node already registered keeps its name and
  a new one registers as `1-bit-bridge`; a library rename never renames it.
- The node uploads **no Tailscale diagnostic logs** (and no network flow
  logs) unless `tailscale.uploadDiagnosticLogs: true` (or
  `BRIDGE_TAILSCALE_UPLOAD_DIAGNOSTIC_LOGS=true`, which the shipped
  `compose.yaml` forwards from `.env`) allows them, and a
  `TS_NO_LOGS_NO_SUPPORT=true` passed to the container keeps them off even
  then. It still talks to Tailscale's coordination server and relays, as any
  Tailscale client does. The consent applies when the bridge's process builds
  its node: a change in `bridge.yaml` takes a restart of the container
  (`docker restart`), and a change of `BRIDGE_TAILSCALE_UPLOAD_DIAGNOSTIC_LOGS`,
  or removing a `TS_NO_LOGS_NO_SUPPORT` passed to the container, takes
  recreating it (`docker compose up -d`, or `docker rm` and `docker run`
  again), since a restart keeps the container's environment. A tailnet that
  requires the logs refuses a node without them, and the admin tile says what
  to change.
- iOS pairs against the node's MagicDNS name
  (`https://onebit-bridge.<your-tailnet>.ts.net` with the `hostname` above,
  `https://1-bit-bridge.<your-tailnet>.ts.net` for a new node without one);
  the bridge serves a real
  Let's Encrypt cert for `.ts.net` **in-process** (no on-disk cert material,
  nothing to publish). Your tailnet must have HTTPS certificates enabled.
- HTTP/3 works over the tailnet too, but the tsnet socket is userspace, so
  quic-go's kernel GSO/pacing optimisations don't apply — throughput is a
  touch lower than a native UDP socket. That's inherent to `tsnet`, not a
  misconfiguration.
- You do **not** publish any host ports for the tailnet path — traffic arrives
  over the tailnet, not the Docker port-forward layer. Publish `7788` only if
  you also want plain LAN access alongside it.

## Logs

The container writes logs to stdout/stderr (no service-manager
log file). Use:

```sh
docker logs -f 1-bit-bridge
```

`bridge logs` and `bridge logs -f` from outside the container
won't work — those CLI subcommands tail
`packaging.DefaultLogPath()`, which is for the host-side service
install. Use `docker logs` for container deployments.

## Troubleshooting

- **`docker build` fails with `failed to parse platform
  this-Dockerfile-requires-BuildKit…`** (or, from a Dockerfile older than
  this note, `failed to parse platform : "" is an invalid OS component`):
  the buildx plugin is missing (or `DOCKER_BUILDKIT=0` is set), so Docker
  used its legacy builder. Install the plugin — see
  [Build it yourself](#build-it-yourself).
- **iOS can't connect**: confirm `7788` is published (`-p 7788:7788`)
  and that the host's firewall (`ufw`, `firewalld`, Synology
  Security Advisor) isn't blocking it. Check
  `docker exec 1-bit-bridge bridge cert info` for the fingerprint
  iOS expects.
- **Library doesn't appear**: confirm the host bind mount is
  readable to UID 100 (the `bridge` user inside the image). On
  Synology / Unraid you may need `--user 0:0` to run as root, or
  fix host-side ownership.
- **First scan never finishes**: tail `docker logs -f`. Most
  failures are NFS-mount or permission flaps — the scanner spares
  affected subtrees from the deletion pass on transient errors,
  so a re-scan after fixing the issue lands cleanly.
