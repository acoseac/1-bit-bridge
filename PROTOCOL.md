# 1-bit Bridge Wire Protocol — v1

This is the **source of truth** for the wire contract between the `1-bit-bridge` server and the `1-bit` iOS app. A verbatim copy is mirrored into the iOS repo at `com.acoseac.dsdplayer/docs/BridgeProtocol.md`; any change here must land in both places in the same PR cycle (see [CONTRIBUTING.md](CONTRIBUTING.md) — "Mirror-PR rule").

## Versioning

- **Protocol version**: `1`.
- Every response carries the header `X-Bridge-Protocol: 1`.
- `GET /v1/health` returns the current protocol version and the server's build version (see below).
- iOS checks `protocolVersion` at pairing (from the `/v1/health` response body) and validates the `X-Bridge-Protocol` header on responses. A mismatch surfaces a clear error and refuses to connect rather than risk silent misbehavior. **The per-response header check enforces on presence only**: an absent or unparseable header passes — the bridge always emits it, so absence typically means an intermediate proxy stripped it (an operator misconfiguration, not a version mismatch). The authoritative version gate is the pairing-time body check; there is deliberately no per-request body fallback.
- **Breaking wire changes bump `protocolVersion`.** Additive, backward-compatible changes (new optional fields, new endpoints) stay at the same version.

## Transport

- **HTTPS only**, HTTP/2 and HTTP/3 (QUIC) preferred. No plaintext HTTP endpoint.
- Server mints a self-signed certificate on first run (see `internal/tls`); iOS pins by the SHA-256 fingerprint captured during pairing. A public-CA cert is also supported if configured.
- **HTTP/3 Discovery**: Server advertises HTTP/3 capability via the `Alt-Svc` header on HTTP/1.1 and HTTP/2 responses. Clients supporting QUIC should upgrade future connections to the advertised UDP port.
- Path segment: all endpoints are prefixed `/v1/`.

## Discovery (mDNS / Bonjour)

The bridge advertises on the local network as `_onebit-bridge._tcp` (DNS-SD / Bonjour) so clients auto-discover it on a LAN. The advertisement carries A/AAAA + SRV records plus a TXT record with these keys:

| Key | Since | Meaning |
|---|---|---|
| `pv` | v1 | Advertised `ProtocolVersion` (decimal). Clients may refuse an incompatible value before attempting a TLS handshake. |
| `host` | v1 | The `<short-hostname>.local` SRV target; lets the client build `https://<host>:<port>` directly without a separate Bonjour hostport resolution. Omitted when the host has no name a certificate can carry: the SRV target is then a name of the bridge's own, which no certificate names, and the client takes `ips` or resolves the service. |
| `port` | v1 | TCP port the v1 API listens on (decimal, 1–65535). |
| `library` | v1 | Operator-set library name (omitted when blank). |
| `ips` | v1 (additive) | Comma-separated **bare** routable IP literals (IPv6 unbracketed) — the same interface-filtered set the A/AAAA records carry, restricted to **global-unicast** (so **link-local is excluded**: IPv6 `fe80::/10` needs a zone index the client can't map; IPv4 `169.254.0.0/16` is an APIPA fallback). Lets the client race direct connections at discovery time and skip slow/flaky `.local` resolution, falling back to `host` when the key is absent. The client builds `https://<ipv4>:<port>` for IPv4 and the bracketed `https://[<ipv6>]:<port>` for IPv6. Capped to fit the 255-byte TXT-string limit, so a client MUST tolerate a truncated or absent list. |

mDNS is a LAN convenience only — once paired, the client stores a durable endpoint (Tailscale IP or public hostname) for remote access. Discovery-time connections still pin the TLS fingerprint captured at pairing; the `ips=` literals present the same leaf certificate, so pinning is transport-agnostic.

## Authentication

- The default rule: every request must carry `Authorization: Bearer <token>` where `<token>` is a minted bearer.
- Four documented exceptions:
  - **`GET /v1/health`** — no auth, so the iOS "Add Bridge" sheet can surface a useful error before the user has pasted a token.
  - **`POST /v1/pairing/requests`** — no auth. The body's `pollSecretHash` (SHA-256 hex of the iOS-generated `pollSecret`) IS the binding: subsequent polls present the matching `pollSecret` raw, server hashes and constant-time-compares.
  - **`POST /v1/pairing/redeem`** — no auth. The body's one-time `code`, from a pairing link, IS the credential (see that endpoint and "Pairing URL scheme").
  - **`GET /v1/pairing/{requestId}` and `DELETE /v1/pairing/{requestId}`** — `Authorization: Bearer <pollSecret>` where `<pollSecret>` is the request-creator's textual encoded form (see "pollSecret wire encoding" below). Server applies `SHA-256` to the bytes of the bearer string and constant-time-compares against the stored hash.
- Tokens are minted by `bridge pair` (or by approving an admin-approval pairing request) and stored server-side as a salted hash.
- An **upload token** is a sign-in of another kind: a bridge makes it for another bridge that sends it music. It opens the routes under "Music from another bridge" (`cloudCopyReceiverV1`) and nothing else: every other route that asks for a token answers it `401`, and those routes answer a paired device's token `401`.
- An unauthenticated request is answered with `401 Unauthorized` and a JSON body:
  ```json
  { "error": "unauthorized" }
  ```
- A valid token with insufficient scope (reserved for future use) returns `403`.

### pollSecret wire encoding (additive, since v1.2)

The `pollSecret` is a **32-byte cryptographic random value, encoded as `base64url` without padding** (RFC 4648 §5, `[A-Za-z0-9_-]`, no `=`). The 32-byte input produces a stable 43-character ASCII string — header-safe, copy-paste-safe, and identical to the encoding `bridge pair`-issued bearer tokens already use.

The textual form is what flows on the wire AND what gets hashed:

- Client generates 32 random bytes → encodes as `base64url` (no padding) → that 43-char string IS the `pollSecret`.
- `pollSecretHash` field in `POST /v1/pairing/requests` is `lower(hex(sha256(pollSecret)))` — i.e. SHA-256 over the UTF-8 bytes of the 43-char encoded string, hex-encoded lowercase (64 chars total).
- `Authorization: Bearer <pollSecret>` carries the same 43-char encoded string.
- Server side: extract bearer → `sha256(bytes(bearer))` → constant-time-compare against the stored hash.

Anchoring the hash to the encoded form (not the raw bytes) means client and server agree on a single canonical representation, eliminating any risk of a divergence where iOS hashes one value and the server hashes another.

## Path semantics

- All client-supplied paths are **relative to one of the server's configured `libraryRoots`**.
- Paths are `/`-delimited regardless of the server OS. The server maps to native separators internally.
- Absolute paths, `..` segments, and symlink-escapes out of a library root are rejected with `400 Bad Request`.
- An empty `path` parameter (or `/`) refers to the top-level of the (single) library root; multi-root support is TBD in a later minor revision.

## Endpoints

### `GET /v1/health`

Pairing probe and liveness check. No auth token required for this endpoint (so the iOS "Add Bridge" sheet can show a meaningful error before the user has pasted their token).

#### Health disclosure

The response has **two shapes**, selected by whether the request carries a valid bearer token. This is not a gate — an unauthenticated caller still gets `200` and the full pre-pairing handshake — it selects how much the bridge says about itself to a stranger.

Withheld from an **unauthenticated** caller:

| field | why |
|---|---|
| `scanState` | carries `tracksIndexed`, the library's size — an inventory number no pre-pairing client needs |
| `latestServerVersion`, `updateAvailable`, `updateReleaseNotesURL` | together these say whether this host is **behind on patches**. Unauthenticated, across the internet, that enumerates every reachable bridge and sorts them by how far behind they are |

Never withheld on the basis of authentication:

`protocolVersion`, `certFingerprint`, `endpoints` and `minClientVersion` **are** the handshake — a client cannot decide whether or how to pair without them. `minClientVersion` in particular is a client-compat floor, not server disclosure: it says which app version this bridge needs, and nothing about its own patch level.

"Never withheld" is not the same as "always present", and the difference is load-bearing for a client. `endpoints` and `minClientVersion` are both `omitempty`: a bridge that can enumerate no reachable URL sends no `endpoints`, and one with no updater wired sends no `minClientVersion`. Their absence means the bridge had nothing to say — it never means the caller was not trusted with it.

`libraryName`, `libraryRoots`, `serverVersion` and `startedAt` are disclosure too, and are **deliberately still sent**. iOS declares all four non-optional in its `HealthResponse`, so withholding them fails `Codable` decoding outright on every shipped app rather than degrading. Narrowing them further requires an iOS release that makes them optional first; the two field groups above were moved precisely because iOS already declares them optional (`ScanState?`, `String?`, `Bool?`), so their absence is decode-safe today.

An **invalid or expired** token is treated as unauthenticated, never as an error. Answering `401` here would break every pre-pairing probe, and a client holding a revoked token would lose the endpoint list it needs to reach the bridge at all.

`ProtocolVersion` is unchanged: every affected field was already optional on the wire.

**Response** (`200 OK`, JSON — the authenticated shape; an unauthenticated caller sees the same document without the four fields above):
```json
{
  "protocolVersion": 1,
  "serverVersion": "0.0.1",
  "libraryName": "My Music Library",
  "libraryRoots": ["Music"],
  "certFingerprint": "AB:CD:EF:01:23:45:67:89:AB:CD:EF:01:23:45:67:89:AB:CD:EF:01:23:45:67:89:AB:CD:EF:01:23:45:67:89",
  "startedAt": "2026-04-23T10:15:04Z",
  "scanState": {
    "lastFullScan": "2026-04-23T11:41:01Z",
    "tracksIndexed": 24518,
    "isScanning": false,
    "pendingDeletions": 0
  },
  "endpoints": [
    "https://192.168.1.10:7788",
    "https://homepc.local:7788",
    "https://100.64.5.9:7788",
    "https://[fd7a:115c:a1e0::f536:e41f]:7788"
  ],
  "latestServerVersion": "0.1.0",
  "updateAvailable": true,
  "updateReleaseNotesURL": "https://github.com/acoseac/1-bit-bridge/releases/tag/v0.1.0",
  "minClientVersion": "1.0.0",
  "upscaleEnabled": false,
  "upnpUpstreamServers": [
    {
      "name": "Chord 2Go",
      "configuredUDN": "uuid:4d696e69-444c-164e-9d41-00b78f5ae46a",
      "pathPrefix": "2go",
      "friendlyName": "Chord 2Go:2go-ars",
      "descriptionURL": "http://192.168.0.62:8200/rootDesc.xml",
      "routedTracks": 15283,
      "online": true
    }
  ],
  "certNotAfter": "2027-05-26T10:15:04Z",
  "leCertNotAfter": "2026-08-22T12:00:00Z",
  "roots": [
    { "name": "Music", "reachable": true },
    { "name": "Audiobooks", "reachable": false, "reason": "offline" }
  ],
  "features": ["pairingEventsSupported", "pushEventsSupported"]
}
```

The four `latestServerVersion` / `updateAvailable` / `updateReleaseNotesURL` / `minClientVersion` fields are an additive extension landed in bridge 0.1.0; they are populated only when the bridge has an updater configured (it polls the GitHub Releases API in the background) and at least one successful poll has cached a result. All four are `omitempty` on the wire — older bridges ship the response without them, and iOS clients MUST tolerate their absence. `updateAvailable` is a JSON boolean carried as a `*bool` server-side, so once a poll has cached a result it is present as an explicit `true` **or** `false` (a "checked, up to date" result is `false`, not an omitted field); it is omitted only when no updater is configured. Clients should decode it as an optional boolean and treat absence as "unknown / not advertised". While the bridge's update checks are off (`update.checkEnabled: false`, see [Updates](#updates)), it advertises no update whatever an earlier check found: `updateAvailable` is `false`, and `latestServerVersion` and `updateReleaseNotesURL` are absent; `minClientVersion` is still sent.

`upscaleEnabled` (additive since v1.2, `*bool` with `omitempty`) reports whether the bridge has the offline PCM-upscaling feature enabled in `bridge.yaml` AND a working `sox` binary available on PATH (a misconfigured server with the flag on but no sox advertises `false` here — graceful degradation). iOS uses this single capability flag to gate every variant-related UI surface for that bridge: when `false` (or the field is absent on a pre-v1.2 bridge), the picker, glyph, and "Generate upscaled" context menu items are all hidden — bridge rows in the library look identical to SMB / local rows, so the user sees no functionality they can't use. Operator opt-in is in `bridge.yaml`'s `upscale.enabled: true`; default is off. See "Upscaling (offline PCM variants)" below for the wire shape on `/v1/manifest` and `/v1/download` when the flag is on.

#### `upnpUpstreamServers`

Additive, `omitempty`. Present when the operator has configured one or more upstream UPnP MediaServers whose libraries this bridge ingests and re-serves. Order matches the operator's config so the list is stable across polls.

The bridge is an **aggregator, not a discovery broker**: an upstream's tracks arrive in `/v1/manifest` as ordinary rows (prefixed with `pathPrefix`) and `/v1/download` proxies their bytes, so a client needs nothing from this block in order to play them. The block exists so a client can *attribute* and *filter* what it already has, and — via `descriptionURL` — optionally reach the upstream on its own.

| field | type | meaning |
|---|---|---|
| `name` | string | Operator-chosen label. Always present. |
| `configuredUDN` | string, omitempty | The `uuid:…` the entry is pinned to. Absent for a manual-URL entry. |
| `pathPrefix` | string | Prepended to every ingested track's manifest path. **This is the membership key**: `track.path` starting with `<pathPrefix>/` identifies tracks routed via this upstream. Always present. |
| `friendlyName` | string, omitempty | The upstream's own `<friendlyName>`. Absent until the bridge has seen it on the LAN. |
| `descriptionURL` | string, omitempty | The upstream's SSDP `LOCATION` — see below. |
| `routedTracks` | int | Count of manifest tracks routed via this upstream. `0` means the feature is wired but no ingest has landed yet. |
| `online` | bool | Whether the upstream is currently reachable **from the bridge**. For a UDN entry, true iff it is presently in the discovery cache (evicted after ≈180 s), so powering the upstream off flips this false while the bridge itself stays up. |

`descriptionURL` is the device-description XML URL the bridge itself fetched (e.g. `http://192.168.0.62:8200/rootDesc.xml`). It exists so a client whose OWN SSDP discovery failed can still add the upstream directly, without the operator hunting for the address — iOS multicast is genuinely unreliable (local-network permission, APs that filter it). It saves the typing; it does not enable anything that was impossible before.

Three properties a client MUST respect:

- **It is not derivable.** The path is vendor-specific (MiniDLNA `/rootDesc.xml`, others `/description.xml` or `/dd.xml`), so host:port from any other field is not enough. Use the string verbatim or not at all.
- **It is a HINT, not a reachability guarantee.** It is reachable from the *bridge*, which is not the same as reachable from the *client* — a guest VLAN or AP client-isolation breaks the second without affecting the first. Treat a failure to connect as ordinary, and fall back to playing the upstream's tracks through the bridge.
- **It is absent more often than present.** Omitted on a public-mode bridge (which would otherwise hand every unauthenticated caller a private LAN address), for an upstream not yet seen on the LAN, and for a manual-URL entry (the operator already has the URL). Absence never means "not trusted with it".

A client that adds the upstream as its own source will then see the same albums twice — once via the bridge's manifest, once directly. That is expected and is the client's to reconcile; the bridge does not suppress either copy.

`scanState.tracksIndexed` counts the bridge's **served** tracks — the same population `/v1/manifest` returns. Since the server-side duplicate filter (bridge v0.1.9, `duplicates.filter`, on by default), copies suppressed as duplicates are excluded here exactly as they are excluded from the manifest and its `total`, so a client comparing this number against its synced library is comparing like with like. This changed the VALUE for libraries containing duplicates, not the field's shape or presence. On a bridge that advertises `wavpackApe` it counts the formats the request declares in `X-Bridge-Formats`, as that request's manifest does (Client formats, under `GET /v1/manifest`), and the response varies on that header.

`scanState.pendingDeletions` (additive since v1.2.x, `omitempty`) is the count of tracks + folders rows (the tracks of the formats the request declares, as `tracksIndexed`'s are: Client formats, below) the scanner has marked missing across recent scans but hasn't yet reached the configured delete threshold for (default 3 consecutive missing scans, configurable via `scanner.deleteAfterMissingScans` in `bridge.yaml`). A non-zero value means the scanner is granting those rows a grace period before reaping — protecting against silent-empty-enumeration failure modes on flaky network mounts (SMB re-auth flap, NFS brownout, libsmb2 timeout returning an empty Readdir). A steadily climbing value indicates a real connectivity problem the operator should investigate. Pre-v1.2.x bridges (created before migration v5) omit the field; iOS and admin UIs treat absence as 0.

`roots` (additive since v1.2, `omitempty`) is the per-library-root reachability snapshot. Each entry's `name` is the root's basename (matches the entry rendered at the top level of `/v1/list`). `reachable` is true when the bridge most recently saw the root's filesystem path respond to a `stat` within the bridge-side probe budget (~2 s). When `reachable` is false, `reason` is a stable machine-readable code: `"offline"` (timeout / unclassified I/O error), `"not_mounted"` (ENOENT on the path), or `"permission_denied"` (EACCES). New reason values may appear over time; clients SHOULD treat unknown reason codes as a generic offline indicator. Probes are server-side TTL-cached (~5 s) so an aggressive `/v1/health` poll cadence doesn't re-stat every network mount. iOS uses this to surface a "Library X offline" hint without paginating `/v1/list`.

`certNotAfter` (additive since v1.2, `*time.Time` with `omitempty`) is the **on-disk self-signed** TLS certificate's `NotAfter` (UTC) — i.e. the cert iOS captures + pins at pairing time and uses for LAN, mDNS, IP-literal, and Tailscale-IP SNI handshakes. iOS uses it to surface a "Bridge cert expires in X days — re-pair to refresh" warning before the cert actually expires and TLS handshakes start failing at Apple's ATS layer (Apple's 397-day cap means operators must re-pair roughly annually). Pre-v1.2 bridges and bridges where cert parsing failed at startup omit the field; iOS treats absence as "no expiry info, never warn".

`leCertNotAfter` (additive in the v0.1.3 follow-up, `*time.Time` with `omitempty`) is the **public-domain Let's Encrypt** certificate's `NotAfter` (UTC) — i.e. the cert served on the operator's autocert domain when iOS dials `https://<autocert.domain>/`. Populated only in public mode (autocert enabled + cert minted on disk); loopback bridges and pre-autocert servers omit the field. Distinct from `certNotAfter` because the two certs follow different rotation schedules (self-signed: Apple's ~397-day cap; LE: ~90 days) and the operator needs both expiries to plan correctly. iOS / operator tooling reads this field live per probe (so background autocert renewals surface without restart) and treats absence as "no LE cert" (= LAN-only bridge).

`minClientVersion` advertises the iOS app version *this bridge* needs from its clients (build-time-injected via `-ldflags -X .../version.MinClientVersion=…`). iOS uses it to surface "your app may be too old for this bridge" hints. It is NOT the floor a *candidate update* would require — that's a Phase B install-side concern and is delivered through admin-console / CLI surfaces, not `/v1/health`.

`endpoints` (additive since v1, optional, may be absent or empty) is the full list of URLs the server is currently reachable at — LAN IPv4/IPv6 (private addresses on a non-Tailscale interface; link-local is filtered because it's not reachable across devices), the `<hostname>.local` mDNS form, and, when Tailscale is up, the node's MagicDNS name and its tailnet IPs (CGNAT `100.64/10` for v4, `fd7a:115c:a1e0::/48` ULA for v6), then any operator `customEndpoints`. A public-mode bridge lists only its `customEndpoints` and its autocert domain. Clients use this to learn new alternates at heartbeat time so they can roam between LAN and Tailscale without re-pairing.

`features` (additive, `omitempty`) is an array of stable, alpha-sorted string capability keys — never top-level boolean fields. Pre-feature bridges omit the array entirely (and any given key may be absent on bridges where its underlying wiring is off); clients treat an absent key as "feature absent". The full key set is documented per feature throughout this spec (`waveform`, `loudness`, `playlistBackup`, `smartPlaylists`, …); two generic ones belong here: `pushEventsSupported` and `pairingEventsSupported` (both additive since v1.3) advertise that this bridge implements the SSE streams documented at `/v1/events` (`upscale.*` + generic push events) and `/v1/pairing/{id}/events` (per-pairing-request push) respectively. iOS uses them to decide whether to subscribe via SSE or fall back to the polling endpoints — bridges that omit them are treated as "polling only". Splitting the two keys means a bridge can support generic push without pairing push (or vice versa) as separate rollout vectors. `syncEvents` (additive, `protocolVersion` stays `1`) sits between `spectrum` and `trackQuality` and advertises that this bridge publishes `favorites.changed`, `playlists.changed` and `library.changed` on `GET /v1/events`. It is present only where all three topics are published. `directMediaV1` (additive) advertises `POST /v1/media-url`. The two answers direct delivery adds to `/v1/read` and `/v1/download` come from a bridge whose operator turned direct delivery on, whether or not it advertises the key; a bridge with direct delivery off serves as it always has.

`demoMode` (additive, v0.1.9) advertises the read-only public demo posture (`demo.enabled` in bridge.yaml — the `bridge.1-bit.app` fixture behind the iOS app's "Add demo bridge" action). On such a bridge the user-data stores are deliberately unwired, so `playlistBackup`, `playlistListRevision`, `playlistsCrossDevice`, `favorites`, `favoritesRevisions`, `playbackHistory` and `playbackHistoryRead` are honestly absent from this array and their mutation endpoints return the same typed `404`s a feature-off bridge returns. `firstIndexedAt` is a library fact, not one of those user-data stores: a demo bridge advertises it once every track row has a date. So is `playlistFiles`: a demo bridge serves the playlist files its library holds. Clients should treat `demoMode` as "label the source as a demo and hard-lock the sync toggles off" — presenting sync controls the server would refuse is the failure this flag exists to prevent. A demo bridge does not publish `favorites.changed`, `playlists.changed` or `library.changed`, and `syncEvents` is absent from `features`. `GET /v1/events` answers `404` `events_not_supported` on a demo bridge, the same polling fallback a bridge with no event broker uses, and the handler returns before it subscribes: the demo token is shared by every client and that route takes a slot in the broker `GET /v1/pairing/{id}/events` also uses. `pushEventsSupported` stays in `features` when the broker is running. `GET /v1/pairing/{id}/events` is unchanged. Everything read-side (manifest, streaming, artwork, waveforms, analysis scalars, smart playlists) behaves normally — including SERVING upscaled / CarPlay-optimized variants when the operator enabled upscaling. The four upscale MUTATION endpoints (`POST /v1/upscale`, `POST /v1/upscale/batch`, `DELETE /v1/upscale/batches/{id}`, `DELETE /v1/upscale/variants`) return `403` `demo_read_only` on a demo bridge regardless of bearer: its token is effectively public, so submitting server work must be impossible even though the feature flags advertise the (read-side) capability. `POST /v1/atlas-ingest` returns the same `403` `demo_read_only` there (v0.1.9): the ingest trusts the authenticated client's PAYLOAD, and a public bearer would let anyone poison the bios served to every demo user. `POST /v1/atlas-harvest/credential` and the `/v1/atlas-meta/*` reads stay open — a demo bridge gets its rich-tier metadata exclusively via its own harvest pull from Atlas (authentic, server-to-server), bootstrapped by an attested client handing it a capability token. `DELETE /v1/atlas-harvest/credential` returns `403 demo_read_only` there: that one credential is shared by every demo user, so one of them switching the harvest off must not stop it for all. `ProtocolVersion` stays `1` — the flag is additive and the absences are the existing feature-off shapes.

**Ordering** (reflects the server's recommendation — clients pick the first URL they can reach):

1. LAN IPv4 (private-unicast on a non-loopback, non-Tailscale interface)
2. LAN IPv6 (a private ULA on a non-Tailscale interface; a global IPv6 ranks as Public)
3. mDNS `<hostname>.local`
4. Tailscale MagicDNS `<node>.<tailnet>.ts.net` (ahead of the tailnet IPs: iOS ATS accepts the bridge's self-signed cert on a `*.ts.net` name but rejects it on a CGNAT IP literal)
5. Tailscale IPv4 (CGNAT `100.64/10`)
6. Tailscale IPv6 (ULA `fd7a:115c:a1e0::/48`)
7. Public (any remaining globally-routable address)
8. Custom (`customEndpoints`, in config order)

The mDNS entry sits between LAN and Tailscale because it's a hostname alias for the same LAN path — on a LAN where resolution works it's a `.local` round-trip to the IPv4 we already listed, and on a LAN where mDNS is blocked (some captive portals, VLAN-segmented networks) the Tailscale entries below it (MagicDNS first) are the correct next step without waiting on a failing `.local` lookup.

### `GET /v1/list?path=<rel>`

Directory listing. Replaces `SMBConnectionPool.list`.

**Response** (`200 OK`, JSON array):
```json
[
  { "name": "Album A", "path": "Artist/Album A", "isDir": true,  "size": 0,        "mtime": "2026-04-20T12:00:00Z" },
  { "name": "01 Track.flac", "path": "Artist/Album A/01 Track.flac", "isDir": false, "size": 12345678, "mtime": "2026-04-20T12:00:00Z" }
]
```

**`isDir`, `size` and `mtime` describe the TARGET of an entry that merely points at its content**, so a listing row agrees with what `/v1/stat` reports and `/v1/download` acts on for the same path. This covers a POSIX symlink and a Windows directory junction (`mklink /J`) alike — the ordinary way an operator parks one album on another volume, and on Windows the only one available to a service account, since a real symlink there needs a privilege it usually lacks. A link whose target cannot be reached (dangling, or a mount that just went away) still APPEARS in the listing, carrying the link's own metadata rather than vanishing from the directory. Clients need no special handling: a linked album is a row with `isDir: true`, and descending into it works.

`reachable` / `reason` (additive since v1.2, both with `omitempty`) appear ONLY on the synthetic root-level entries returned in multi-root mode for an empty `path` query. Ordinary directories and files inside a root omit both fields. `reachable` is a `*bool` (the zero-value-omits-`false` rule means pointer is needed to send explicit `false`). When `reachable` is `false`, `reason` carries the same stable code set as the `roots` block of `/v1/health` (`"offline"`, `"not_mounted"`, `"permission_denied"`). Pre-v1.2 iOS ignores the field; iOS 1.2+ uses it to render a "library offline" hint instead of inferring from a silent zero-size row.

### `GET /v1/stat?path=<rel>`

Single-entry stat. Replaces `SMBConnectionPool.stat`. Used by the iOS scanner's folder-mtime skip logic.

**Response** (`200 OK`, JSON):
```json
{ "mtime": "2026-04-20T12:00:00Z", "isDir": true, "size": 0 }
```

`reachable` / `reason` (additive since v1.2, both with `omitempty`) populate when the requested path identifies a configured library root. On a healthy root, `reachable: true` is emitted (no `reason`). On an unreachable root, the server responds `200 OK` with `reachable: false` + the relevant `reason` instead of falling through to a 404 — this lets iOS distinguish "library is offline" from "user typed an unknown path", which the pre-v1.2 shape conflated. Descendants of a root (file or subdirectory inside a library) omit both fields.

### `GET /v1/read?path=<rel>`

Ranged byte read. The request MUST carry a `Range: bytes=<start>-<end>` header. Unranged requests are rejected with `400 Bad Request` carrying `{"error":"range_required","message":"use /v1/download for unranged reads; /v1/read requires a Range header"}` — use `/v1/download` for whole-file reads. (RFC 7233 reserves `416 Range Not Satisfiable` for ranges outside the resource; a missing header is a request-shape error, not an out-of-range one.)

**Response** (`206 Partial Content`, binary) with `Content-Range` and `Content-Length` set.

Replaces `SMBConnectionPool.readRange`. Used for ID3v2 / Vorbis tag-header windows (typically 64–128 KB), though the iOS-side manifest fast path replaces most of these calls.

`variant` (additive, optional) selects a rendition exactly as on `/v1/download`, with the same answers.

On a bridge that serves a hosted library, a library held, for whatever reasons, or being deleted answers `403 library_held` with `X-Onebit-Error-Scope: library`, confirmed or not, and one whose hold the bridge cannot read, or reads active and has not confirmed, answers `503 policy_unavailable` (the error table); a read the hold stops admitting ends short of its length. A track routed from an upstream server is never held.

### `GET /v1/download?path=<rel>[&variant=<id>]`

Whole-file stream. Supports `Range: bytes=<a>-<b>` for resumable downloads and for the iOS hybrid pre-cache waiter.

**Response**: `200 OK` for unranged, `206 Partial Content` for ranged. `Accept-Ranges: bytes` is always set. `Content-Length` is always set.

Replaces `SMBConnectionPool.download` and `SMBConnectionPool.downloadStreaming`.

On a bridge that serves a hosted library, while the library is held for a lapse alone (its reasons exactly `lapsed`), downloads are served, ranges included, and go on across that hold's placement or release. Any other hold, a deletion, or a hold the bridge cannot confirm refuses a download (`403 library_held` with the library scope, or `503 policy_unavailable`) and ends one in flight short of its length; a change of the hold the bridge saw no poll of, or a confirmation that lapsed while the download was paused, ends a download in flight short of its length too, and a fresh or `Range`-resumed request is served once the hold is confirmed again. A client resumes with a `Range`. A track routed from an upstream server is never held.

`variant` (additive since v1.2, optional): selects an alternate rendering of the source instead of the original. Value is one of the IDs the bridge advertised on the source's `Track.variants` array in `/v1/manifest`. Today's only producer is `bridge upscale`, which mints `upscaled-<schemaVersion>-<targetRate>-<targetBits>` IDs (e.g. `upscaled-v1-176400-24`). Path validation runs on `path` first — a malformed `path` is rejected with the standard 400 family before any variant lookup.

**Variant-specific responses:**
- `404 variant_not_found`: no row exists for that `(path, variant)` pair. iOS treats this as "fall back to the original on the next playback". Switching upscaling off does not produce it: a rendition whose row exists is served with the feature off too, with the same answers as with it on (see "Feature gate semantics" under "Upscaling (offline PCM variants)").
- `410 Gone variant_stale`: a row exists but the source file's mtime/size has drifted since the sidecar was minted. iOS handles this the same way as a 404 (fall back to playing the original); the only difference is the error message surfaced in diagnostics ("variant expired" vs "variant not found"). The sidecar stays on disk; the operator's recovery is `bridge upscale --force <track>`.
- `410 Gone variant_missing_on_disk`: the row points at a sidecar file that's been removed under the bridge's feet (manual cleanup). iOS falls back to the original; `bridge upscale --gc` reconciles.

### `POST /v1/media-url` (additive; `directMediaV1`)

Says where a client fetches one representation of a track: from the media host, through a capability URL of at most ten minutes (`direct`), or from this bridge (`bridge`). The `directMediaV1` key in `/v1/health.features` advertises it; a bridge without the key answers this route `404` `direct_media_not_supported`, and a client without it uses `/v1/read` and `/v1/download` as before. Bearer-authenticated like every file route. `ProtocolVersion` stays 1.

**Request:**

```http
POST /v1/media-url
Content-Type: application/json

{"path":"Artist/Album/Track.flac","variant":null}
```

The body is one JSON object of at most 4 KiB with these members and no other:

| Member | Type | Meaning |
|---|---|---|
| `path` | string, required | The track's path, as `/v1/download` takes it. For an SACD image's track, the image's own path: a virtual track path answers `404` `not_found`, as on `/v1/read` |
| `variant` | string or null, optional | A rendition's id from the track's `variants` in `/v1/manifest`; absent or null for the original |

A client never chooses a tenant, bucket, key or lifetime: a body with any other member is `400` `bad_request`.

**Response** (`200 OK`, `Cache-Control: no-store`), one of two shapes:

```json
{
  "delivery": "direct",
  "url": "https://media.example/media?t=<opaque-capability>",
  "expiresAt": "2026-11-24T12:10:00Z",
  "size": 123456789,
  "objectVersion": "<opaque-validator>",
  "etag": "\"<opaque-validator>\""
}
```

The client fetches `url` from a session of its own: no bearer token, cookie or client credential, ordinary certificate and host validation, redirects refused, the bridge's pinning untouched. The URL serves GET and HEAD and one range a request, as many ranges as the client needs, until `expiresAt`, at most ten minutes after the answer; a client asks again before new work near it. `size`, `objectVersion` and `etag` describe exactly the bytes the URL serves, and a resume sends `etag` as `If-Range`.

```json
{ "delivery": "bridge", "reason": "local_variant" }
```

| `reason` | When | The client fetches from this bridge |
|---|---|---|
| `not_migrated` | This library's music is not delivered directly yet | the original |
| `publication_pending` | The file arrived or changed on this bridge, and its copy for direct delivery is not ready | the original |
| `local_variant` | A rendition: renditions are this bridge's own files | the rendition, with `variant` |
| `non_r2_source` | The track lives on an upstream UPnP server, or outside the library direct delivery covers | the track |
| `operator_rollback` | The operator has paused direct delivery | the original |
| `signer_unavailable` | Direct delivery cannot be resolved now, and this bridge may serve the track itself: the media signer gave no answer, or said that it cannot decide now, and `/v1/read` would serve the track to this app, judged by the `X-Client-Version` it sent here. A signer that gives no answer cannot give a refusal of its own either (`fair_use_refused` among them), nor can one the bridge does not ask, for up to 10 seconds after an unanswered request. What bounds the bytes the bridge then serves is its judgement of each fetch as it comes, by the app's version, the delivery policy and the library hold; no rate limit or quota of its own counts them | the original |

A client fetches from the bridge exactly as without `directMediaV1`, on the endpoint of its operation: a range window on `/v1/read`, a stream or a download on `/v1/download`, a rendition with `&variant=<id>` on either. A client takes a `reason` it does not know for a `bridge` answer. A `bridge` answer carries no lifetime: the bridge judges the fetch again from what it knows when the fetch comes, so a file replaced since is judged as the file it is now (the refusals under "Fetching from the bridge", below), and a client refused there asks this route again once and follows that answer, a second refusal stopping it.

**Errors.** Each carries `X-Onebit-Error-Code` with its code, whether or not the bridge advertises `directMediaV1`, and the JSON body repeats it; a HEAD's error carries the header alone.

| Status | `error` | When |
|---|---|---|
| 400 | `bad_request` | The body is not one JSON object of at most 4 KiB holding a string `path`, an optional `variant` and nothing else |
| 400 | `invalid_path` | `path` is malformed, names no library root, or names a directory or something that is not a file, or the media signer does not take it as this library's music |
| 400 | `invalid_variant` | `variant` is neither null nor a rendition id (1 to 128 bytes of `[a-z0-9-]`), a value of another type included |
| 401 | `unauthorized` | Missing or invalid bearer token |
| 403 | `fair_use_refused` | The media signer refuses this library's music |
| 403 | `library_held` | This library is held or being deleted, the bridge's library hold or the media signer says so; carries `X-Onebit-Error-Scope: library`. The route resolves playback, so on a bridge that serves a hosted library a hold for a lapse alone (its reasons exactly `lapsed`) refuses it, where `/v1/download` may still serve an export |
| 404 | `not_found` | Nothing at `path`, an SACD image's virtual track path included |
| 404 | `variant_not_found` | The track has no rendition `variant` |
| 404 | `direct_media_not_supported` | This bridge does not advertise `directMediaV1` |
| 405 | `method_not_allowed` | Any method but POST; carries `Allow: POST` |
| 410 | `variant_stale` | The rendition is older than its source |
| 410 | `variant_missing_on_disk` | The rendition's file is gone |
| 429 | `rate_limited` | Too many capability requests for this library; carries `Retry-After`, 1 to 3600 seconds |
| 500 | `internal` | Server-side failure |
| 503 | `media_unavailable` | Direct delivery cannot be resolved now, and this bridge does not offer the track itself (where it does, the answer is `bridge` with `signer_unavailable`, above); may carry `Retry-After`, 1 to 60 seconds |
| 503 | `policy_unavailable` | The delivery policy that decides this track cannot be read now, the bridge's or the media signer's |

A `503` never means "fetch from the bridge instead": a client fetches from the bridge only on a `bridge` answer, with the one exception under "When the media host cannot be reached", below. This route draws from no rate-limit bucket of the bridge's: it is a read, and the media signer's own limit answers its `429`. It never answers `forbidden`, which is the media host's word alone; a bridge's routes for a mirrored library, where it has them, are another surface with a contract of their own.

#### Fetching from the bridge under direct delivery (additive; `directMediaV1`)

Where the bridge's operator has turned direct delivery on, whether or not the bridge advertises `directMediaV1` (it advertises the key while it resolves), `/v1/read` and `/v1/download` add two answers, for a track's original alone, never for a rendition or a track proxied from an upstream server:

| Status | `error` | When |
|---|---|---|
| 403 | `direct_media_required` | This library's music is delivered directly now, and this app predates direct delivery: update the app |
| 503 | `policy_unavailable` | The bridge cannot read a current delivery policy; ask again later |

There, every error `/v1/read` and `/v1/download` write carries `X-Onebit-Error-Code`, but for net/http's own answers to a path or method no route serves, `http.ServeContent`'s own `416` and `412`, and an upstream server's answer relayed (see Error responses). `/v1/read` takes `&variant=<id>` exactly as `/v1/download` does, with the same `404` and `410` answers.

#### The media host's answers

The media host, not the bridge, serves a capability URL. Its errors carry `X-Onebit-Error-Code` and a JSON body that repeats the code (a HEAD's error, the header alone); an edge block of the host's network may carry none, and never means the bridge will serve the bytes. Its codes: `400` `invalid_range`, `unsupported_range`; `401` `invalid_token`, `token_expired`, `unknown_key_id`; `403` `forbidden`, `fair_use_refused`, `direct_disabled`; `404` `not_found`; `405` `method_not_allowed` with `Allow`; `412` `object_changed`, `precondition_failed`; `416` `range_not_satisfiable` with `Content-Range: bytes */<size>`; `429` `rate_limited` with `Retry-After`; `503` `media_unavailable`, `policy_unavailable`.

**What a client does on each refusal.** It fetches from the bridge only on an explicit `bridge` answer: a refusal, and a failure of authentication, TLS or transport, never sends it there by itself, with the one exception below the table.

| Code | From | The client |
|---|---|---|
| `token_expired`, `unknown_key_id` | the media host | asks `POST /v1/media-url` again once, for a fresh URL, and follows that answer; a second refusal stops it |
| `direct_disabled`, `not_found` | the media host | asks `POST /v1/media-url` again once and follows that answer; a second refusal stops it |
| `object_changed`, `precondition_failed` | the media host | asks `POST /v1/media-url` again once and starts the fetch over from that answer, never resuming bytes of the old one; a second refusal stops it |
| `invalid_token`, `forbidden` | the media host | surfaces it, asking nothing more for it |
| `fair_use_refused` | the media host or this route | surfaces it, asking nothing more for it |
| `library_held` | this route | surfaces it for the whole library, not one track, asking nothing more for it |
| `invalid_range`, `unsupported_range`, `range_not_satisfiable` | the media host | corrects its request: one range a request, within `size` |
| `rate_limited` | the media host or this route | asks again once `Retry-After` has passed |
| `media_unavailable`, `policy_unavailable` | the media host or this route | asks again later, after `Retry-After` where the answer carries one |
| `variant_not_found`, `variant_stale`, `variant_missing_on_disk` | this route | asks again for the original, as `/v1/download` answers it |
| `direct_media_not_supported` | this route | uses `/v1/read` and `/v1/download`, as without `directMediaV1` |
| `not_found`, `invalid_path` | this route | surfaces it: nothing at that path is this library's music now |
| `bad_request`, `invalid_variant`, `method_not_allowed` | this route | surfaces it: the request is the client's to correct |
| `unauthorized`, `internal` | this route | as on every route |

**When the media host cannot be reached.** A client that is starting a track for a listener who is waiting for it may go on through the bridge where its first request for that track at the media host failed in transport (the name did not resolve, no connection, a connection lost or timed out) before one byte of the file came. A TLS failure, any answer of the media host's and a device with no network are not that. The client asks `POST /v1/media-url` again, once, and only a `200`, `direct` or `bridge`, lets it go on: it then fetches the track's original from this bridge once, whole and from byte 0. Any other answer, or none, stops it, and so does a refusal of that fetch, which the bridge judges as any other; `direct_media_not_supported` stops it too, until the next time the track is played. It never does this for a download, a preload or any other transfer no listener is waiting for, and never to continue bytes it already has.

### `GET /v1/manifest?since=<rfc3339-mtime>`

Pre-built library manifest. Replaces the iOS scanner's Phase 1 (folder walk) and Phase 2 (tag enrichment) entirely — the iOS side upserts the returned tracks straight into its SwiftData store.

The manifest describes the bridge's **served set**: when the server-side duplicate filter is active (`duplicates.filter`, on by default since v0.1.9), the non-winning copies of a duplicate group are excluded from `tracks`, from `total`, and from `enrichmentProgress.tracksTotal` — the counts always agree with the rows a client can actually fetch. Suppressed copies remain fully downloadable by path (`/v1/download`, `/v1/read`, `/v1/stat`) so clients holding older manifests keep working, and a copy that stops being suppressed re-enters delta syncs via an `indexed_at` advance. This is a serving decision, not a wire change: the shape is unchanged and `protocolVersion` stays 1.

Query parameters:
- `since` (optional): if set, only tracks whose server-side **`indexed_at` watermark** advanced past `since` are included (folders filter on their `mtime`). This is deliberately NOT file mtime — enrichment, metadata reconciliation, variant writes, and duplicate-suppression lifts all strict-advance `indexed_at` precisely so incremental syncs surface them without the file changing on disk. (An earlier revision of this document said "mtime > since" for tracks; that was a documentation error — the behaviour has always been the indexed watermark.) If unset, the full manifest is returned.
- `limit` (optional, **v1.1+**): positive integer. Server returns up to `limit` tracks in a single paginated page. Must NOT be combined with `since` (returns 400 — since-deltas are small by construction).
- `cursor` (optional, **v1.1+**): opaque token from the previous page's `nextCursor`. On the first page, omit. Iterate until `nextCursor` is null in the response.

Delta deletions (additive, since the deletion-journal batch — `protocolVersion` stays `1`):
- A **delta** response (`since` set) MAY carry two additional top-level fields sourced from the server's deletion journal:
  - `deleted` (`[string]`, `omitempty`): library-relative track paths whose rows were **removed** — or duplicate-suppressed out of the served set — since the client's `since` cursor. The client should delete its rows for these paths (its own remap/heal machinery applies first, exactly as on a full-scan prune). A path never appears in both `tracks` and `deleted` within one response. Paths use the same relative form `Track.path` uses (no leading slash).
  - `deltaIncomplete` (`bool`, `omitempty`): `true` when the server cannot answer the cursor with a **complete** deletion list — the cursor predates the journal's coverage window (journal created after the client's last sync, a mass-delete coverage reset, an update over rows the client format gate now holds back (WavPack and Monkey's Audio, below), or retention pruning — tombstones are kept ~180 days), the list overflowed the response cap (~20k), or the journal could not be read. When set, `deleted` is absent and the client SHOULD escalate to a full sync to reconcile removals. The delta's `tracks` remain valid either way.
- **Full and paginated responses never carry either field** — their track list is authoritative and the client's full-scan diff owns deletions there.
- Clients MUST NOT infer deletion from a path's absence in a delta (unchanged rows are legitimately absent); `deleted` is the only delta deletion signal. Pre-journal clients ignore both fields and keep the old behaviour (deletions arrive via full sync only).
- Server-side, every track-DELETE writer journals its reaped paths in the same transaction (a threshold reap, an explicit batch/prefix delete, a clear-missing sweep, a duplicate-suppression transition), and re-adding a path — or a suppressed copy returning to the served set — clears its tombstone.

Pagination semantics:
- Pages are ordered by track `path` ASC; the cursor is the last path of the previous page, or, for a request that declares formats in `X-Bridge-Formats`, an opaque token naming them and that path (a cursor of other formats is `410` `manifest_cursor_view`: Client formats, below).
- **First-page-only fields.** `folders` and `total` are sent only on the first page (request has no `cursor`). Subsequent pages omit them to avoid ~250k rows of redundant JSON on a 50k-track library with 5k folders. `libraryRoots` and `generatedAt` are cheap scalars and ship on every page.
- A short read (fewer rows than `limit`) or empty page means the iteration is done; `nextCursor` is absent.
- Server enforces an upper bound (5000 today) on `limit` silently — a client requesting more gets capped but not rejected.
- Clients that don't send `limit` get the v1.0 single-shot response; no compatibility break.
- Clients MUST treat `folders` and `total` as "absent on mid-run pages" — binding scan-state UI off the first page and ignoring these keys on later pages is the safe pattern (v1.1 iOS does exactly this).

**Response** (`200 OK`, JSON, potentially large — server SHOULD set `Content-Encoding: gzip` when the client's `Accept-Encoding` allows):
```json
{
  "version": 1,
  "generatedAt": "2026-04-23T11:41:01Z",
  "libraryRoots": ["Music"],
  "folders": [
    { "path": "Music/Artist/Album", "mtime": "2026-04-20T12:00:00Z" }
  ],
  "tracks": [
    {
      "path":           "Music/Artist/Album/01 Track.flac",
      "size":           12345678,
      "mtime":          "2026-04-20T12:00:00Z",
      "firstIndexedAt": "2019-03-04T05:06:07Z",
      "title":          "Track Title",
      "artist":         "Artist",
      "albumArtist":    "Artist",
      "album":          "Album",
      "trackNumber":    1,
      "discNumber":     1,
      "year":           2024,
      "genre":          "Electronic",
      "duration":       240.5,
      "sampleRate":     96000,
      "bitsPerSample":  24,
      "isDSD":          false,
      "sampleFormat":   "integer",
      "replayGainTrackDB":  -7.2,
      "replayGainAlbumDB":  -7.0,
      "musicBrainzTrackID": "...",
      "musicBrainzAlbumID": "...",
      "artworkMBID": "...",
      "artworkVersion": "...",
      "artistMBID": "...",
      "enriched": true,
      "composer": "Ludwig van Beethoven",
      "conductor": "Herbert von Karajan",
      "work": "Symphony No. 5 in C minor, Op. 67",
      "originalYear": 1808,
      "bpm": 108
    }
  ],
  "nextCursor": "Music/Artist/Album/last-track.flac",
  "total": 4823,
  "enrichmentProgress": {
    "tracksTotal":    4823,
    "tracksEnriched": 4810,
    "lastEnrichedAt": "2026-04-23T11:40:55Z"
  }
}
```

`nextCursor` and `total` are omitted on non-paginated responses (back-compat).

Field-for-field, this is a serialization of the iOS `Track` / folder rows in [`LibraryModels.swift`](https://github.com/acoseac/1-bit/blob/main/com.acoseac.dsdplayer/LibraryModels.swift); additive server fields not understood by the iOS decoder MUST be ignored rather than rejected.

#### First-indexed date — `firstIndexedAt` (additive; the column since migration v53)

`firstIndexedAt` (`*time.Time`, `omitempty`, RFC 3339 UTC) is when this bridge first indexed the track's path. It is the library's one added-date, so every device that syncs the bridge can order "Recently Added" the same way. The design and its reasoning are the iOS repo's `docs/CrossDeviceSync.md` §9.

- **Written on insert only.** An update of the same path, a retag, a re-extraction, enrichment and an extractor-version stamp leave it, so a retagged album keeps its date. It is NOT `indexed_at`, the delta watermark, which advances on all of those.
- **Every open fills a row whose date is still null** from the row's stored file mtime — a zero or future mtime becomes that open's clock — and does not advance `indexed_at`, so a filled date reaches a client only through a full manifest. (Migration v53 added the column; v54 the carry generation and the null-date index.)
- **Carried across a rename or a root flip.** A case-only rename copies the previous row's date into the new insert. A library-root flip copies the date saved under the root's folder name plus the path within that root, the same key in both storage forms. Adding a root prefixes the existing root's folder name. A collapse keeps only the surviving root's rows, whose stored path already begins with that folder name. A scan still in the single-root form looks the date up by prefixing its root's folder name. A multi-root scan looks the stored path up directly. A file that arrives in a root the flip added receives the scan clock. The saved dates carry a generation and the storage form the library will have after the flip. A full scan clears only the generation it loaded, and only when the library is already in that form, so a scan still walking the previous roots leaves the dates for the scan that follows. A record taken when the library has already been wiped keeps the saved keys and moves them onto the generation and form of that record.
- **A re-add gets a new date.** A folder move made outside the bridge is a re-add and receives a new date, as does a file that returns after the missing-scan threshold. On a case-sensitive volume that holds both spellings of one path, the new spelling can receive the old date even though the old row stays.
- **Absence on a row makes no claim**: the bridge predates the column, the fill has not reached that row, or the date was not copied across a move yet.
- **The health key `firstIndexedAt`** in `/v1/health.features` is advertised only once every track row has a date and the manifest is serving the field; the key is omitted until then, and while that count cannot be read. The count is cached with the other health counts: once every row has a date the key stays for the process, a miss is rechecked, and a timeout is not stored as ready. **A client reads the field only from a bridge that advertises the key**, never because every row it received happened to carry it.
- `ProtocolVersion` stays `1`. Old apps ignore the field.

**What the iOS app does with it** (only on a bridge advertising the key, read from the `/v1/health` probe each sync makes; when the probe gives no answer, the cached feature set may still date new rows but never starts the one-time pass below. SMB, UPnP and on-device sources keep their per-device date):

- A new bridge row's added-date (`Track.firstSeenAt`) is the earliest of `firstIndexedAt`, the date of the deleted row it restores, and now. The app applies a present value only when it is earlier than the date it stores, so a later `firstIndexedAt` never moves a date.
- Once per bridge, the first sync after the key appears is one PAGINATED full sync (`limit` / `cursor`), never a rewound since-delta. After it commits, the rows this device already had move to `firstIndexedAt` where it is EARLIER than their own date, and their albums follow. A lossy pull, a pull whose tracks carry no date, a pass that fails to save or is cancelled, or a share deleted meanwhile leaves the bridge unmarked, so a later sync tries again — but a full pull made only for this pass is retried no sooner than an hour later, doubling to a day; a full pull that was due anyway takes the pass with no wait.

#### Per-track `enriched` (additive, since v1.1)

`enriched` is set on every track to `true` once the bridge's enrichment loop has processed the row (regardless of whether MusicBrainz / Cover Art Archive / Deezer returned matches — empty lookups still flip the bit, see `markSkipped` in `internal/enrich/enricher.go`). `false` means the row is still queued for the enricher.

Pre-v1.1 servers omit the field. Clients MUST treat absence as "fully enriched" — the conservative back-compat assumption (matches the pre-flag behaviour where the iOS scanner unconditionally treated bridge tracks as parsed). **The per-track field is currently reserved on iOS**: it is decoded but not yet consumed. The Deezer-miss suppression it was designed for is implemented against the manifest's aggregate `enrichmentProgress` block instead (`tracksTotal` / `tracksEnriched` / `lastEnrichedAt`, with a 24 h freshness gate on the timestamp), which answers "is the bridge still enriching?" without a per-row signal. A future per-row consumer can adopt the field without any wire change.

#### Deriving per-track enrichment state (no new field, since v1.1)

A client renders a per-track "pending / matched / no-cover" badge purely from the two fields the manifest already carries — there is **no dedicated state field on the wire**, and none is planned:

| `enriched` | `artworkMBID` | State | Meaning |
|---|---|---|---|
| `false` (or absent¹) | — | **pending** | still queued for the enricher; while enrichment is on, a cover may still appear |
| `true` | present | **matched** | a cover is cached and served by `/v1/artwork/{mbid}` |
| `true` | absent | **missing** | enriched, but no cover was found anywhere (MB / CAA / CAA-release-group all missed, or there was no MB match) — a persistent coverage gap |

¹ Absent `enriched` (a pre-v1.1 server) is treated as "fully enriched" per the back-compat rule above, so those tracks resolve to **matched** / **missing** by `artworkMBID` presence — never **pending**. A `local-<sha256>` `artworkMBID` (a curated `cover.jpg` / embedded APIC) is a present value, so it reads as **matched**.

**A transient failure is deliberately indistinguishable from pending.** On an upstream outage the bridge leaves `enriched` at `false` (the `IsTransient` guard) precisely so the row is retried — so a client cannot, and should not try to, tell "still queued" apart from "failed transiently, will retry" from the manifest alone. Both present as **pending** and both self-heal. Operators who want the pending / matched / missing *counts* for the whole library read them from the loopback admin console (`GET /api/enrichment`), which derives the same split server-side.

**While enrichment is off.** An operator can switch the bridge's enrichment off (`enrich.enabled: false`, backlog B617): the enricher then takes no turn and stamps no row, so a row it has not processed stays `enriched: false`, and its **pending** means queued for a turn that comes only once enrichment is on again, not that a cover may still appear. Nothing already fetched is removed or hidden: `enriched`, `artworkMBID`, `artistMBID` and the covers and portraits the bridge cached stay as they are, and are served. A shipped app needs nothing: the wire shape is unchanged, and the rows that waited are processed when enrichment is on again.

#### Withdrawn artist id — `artistMBIDWithdrawn` (additive)

`artistMBIDWithdrawn` (string, `omitempty`) is the artist id this row carried until the bridge found that it is another artist's: an older bridge that did not find a performer took the album artist's id for the performer's tracks. The row's `artistMBID` is now the performer's own id, or absent, and never equals this one. The field comes with the corrected row in an ordinary delta, since the correction advances `indexed_at`, and in every full manifest. **A client that keeps one id per artist drops this id, with the picture and the text it fetched by it, for the artist the row credits (`artist`), unless another row of that artist still carries it as its `artistMBID`.** Its absence says nothing: the bridge may have found no wrong id on the row, may predate the field, or may have read the file again since its content changed. `ProtocolVersion` stays `1`, and a client that predates the field ignores it. A client that gains the field on an existing pairing reads one full manifest, or one delta from a cursor before 2026-12-29 (no bridge sent the field earlier), because the deltas it took before may have carried corrections it ignored.

#### Manifest-level `enrichmentProgress` (additive, since v1.1)

`enrichmentProgress` is a snapshot of library-wide enrichment status at manifest-build time:

- `tracksTotal` — total track count in the store. Same number as the top-level `total` in paginated mode; included redundantly here for convenience on non-paginated full-manifest responses (where `total` is absent).
- `tracksEnriched` — number of tracks past the enrich pass (`enriched_at != 0`).
- `lastEnrichedAt` — UTC wall-clock of the most recent successful `MarkEnriched` call across the whole library. Absent (omitempty) when no track has ever been enriched.

iOS uses this to render an "Enrichment in progress (X / Y)…" footer and gates the suppression-of-negative-cache behaviour on a 24h freshness check on `lastEnrichedAt` — a bridge that went idle a week ago shouldn't make the iOS UI claim enrichment is "still happening".

**Pagination behaviour.** `enrichmentProgress` is populated only on the **first page** of a paginated full-manifest response (request has no `cursor`) and on every non-paginated response. Same first-page-only convention as `folders` / `total` — the values are stable across a pagination run, so iOS snapshots them off the first page and ignores any later pages.

**Absent while enrichment is off.** A bridge whose operator has switched enrichment off (`enrich.enabled: false`, backlog B617) omits `enrichmentProgress` from every manifest response, full, paginated first page and `since` delta alike, a delta that carries no row included: no enrichment is in progress, and a block whose `tracksEnriched` stays below `tracksTotal` would read as "Enrichment in progress" for as long as the switch is off. `/v1/manifest` carries no validator, so every sync gets a whole response. The iOS app clears its footer after a sync it does not run silently whose response carried no block: its next full sync, or a delta it does not run silently, clears it with no app change. A delta it runs silently, the ones an event or a gap probe starts, leaves the footer as it stands until such a sync. When enrichment is on again, the block is back on the next response. The per-track `enriched` field is unaffected.

Both fields are additive — `ProtocolVersion` stays at `1`. Pre-v1.1 servers omit them; pre-v1.1 clients ignore them.

#### Classical metadata (additive, since v1.3)

`composer`, `conductor`, `work`, `originalYear`, and `bpm` are populated by the bridge's extractor when the source tags carry them. All five are `omitempty` — pre-v1.3 bridges emit nothing here and iOS treats absence as "no classical metadata". String fields (`composer` / `conductor` / `work`) ship the tag value verbatim after the standard display-name normalization; integer fields (`originalYear` / `bpm`) ship as `*int` so a zero-valued source can be distinguished from an unset one.

iOS surfaces these on a third subtitle line in track rows ("Composer: X" with conductor fallback) and as a "Conducted by X" header on albums where ≥80% of tracks share a conductor. Source-tag coverage: ID3v2 `TCOM` / `TPE3` / `TXXX:WORK`, else `TIT1` (`TT1` in ID3v2.2; MusicBrainz Picard's default mode writes the work to `TXXX:WORK` and the grouping to `TIT1`) / `TORY` / `TDOR` / `TBPM`; Vorbis-comment `COMPOSER` / `CONDUCTOR` / `WORK` / `ORIGINALDATE` / `BPM`; MP4 `©wrt` / `cond` / `©wrk` / `BPM`. The bridge tag layer is the single source of truth — iOS no longer extracts classical fields from local sources on bridge shares.

#### Multi-value artist preservation (additive, since v1.3)

Source-tag multi-value `ARTIST` / `ALBUMARTIST` (FLAC Vorbis arrays, MP4 raw `[]string`) are preserved by the extractor and serialised as a `; `-joined scalar string on the existing `artist` / `albumArtist` fields. The wire shape stays scalar; the iOS app splits on `; ` and exposes a sub-menu picker on multi-artist rows. Pre-v1.3 extractors silently collapsed multi-value tags to whichever single value the underlying library returned first; the v1.3 behavior is backwards-compatible (single-artist sources are unchanged).

#### Compilation flag — `compilation` (additive, since ExtractorVersion 17)

```json
{ "path": "Music/Various/The Annual/01.flac", "size": 12345678, "mtime": "…", "artist": "Performer A", "albumArtist": "Ministry of Sound", "album": "The Annual", "compilation": true }
```

`compilation` is `true` when the file's own tags mark it part of a compilation: ID3v2 `TCMP`, MP4 `cpil` or a Vorbis `COMPILATION` comment, set to `1`. Only `1` counts; `0`, `true` and an absent tag all read as unflagged. It comes from the same read that has long made the bridge fill `albumArtist` with `"Various Artists"` for a flagged file that has no album artist. That fill is unchanged, so a flagged track whose album artist IS tagged (a DJ mix, a label sampler) keeps it and now also carries the flag.

- **Only `true` is meaningful.** The field is `omitempty`, so an unflagged track and a track from a bridge that predates the field look the same. Absence makes no claim; a client combines the flag with its other signals, such as a Various-Artists `albumArtist`, rather than reading absence as proof of an ordinary album.
- The iOS app uses it, with Various-Artists `albumArtist` markers, to keep artists who appear only on compilations out of its Artists list.
- A bridge upgraded to ExtractorVersion 17 re-extracts every file once. Flagged tracks gain the key and advance `indexed_at`, so a delta sync pulls them; every other track re-extracts byte-identical and stays out of the delta, except SACD ISO virtual tracks, which re-expand on every ExtractorVersion bump. `ProtocolVersion` stays `1`.
- An app that predates the field consumes that delta without it. The iOS app therefore reaches back to a fixed date, once per bridge, on its first sync after gaining the field, so the flag arrives whichever side updated first.

#### Explicit flag — `explicit` (additive, since ExtractorVersion 23)

```json
{ "path": "Music/Band/Album/01.m4a", "size": 12345678, "mtime": "…", "artist": "Band", "album": "Album", "explicit": true }
```

`explicit` is `true` when any of the file's own signals says so. A clean value does not cancel another signal. The bridge's extractor and the iOS app apply the same verdict, in one pure function on each side (the bridge's `ExplicitVerdict`, the app's `ExplicitContent.verdict`):

- an MP4/M4A/ALAC `rtng` atom whose integer is `1` or `4` (`2` is clean, `0` or a missing atom is none). A present `0` or `2` does not hide another signal in the same file;
- `ITUNESADVISORY` or `EXPLICIT`, the field name matched exactly, ignoring case, with no separator folding (`ITUNES_ADVISORY` is not that field): the MP4 freeform atom `----:<any mean>:ITUNESADVISORY` or `----:<any mean>:EXPLICIT`, a Vorbis comment (FLAC, Ogg Vorbis, Opus, Ogg FLAC), or an ID3v2 `TXXX` of that description (MP3, DSF, and an ID3 chunk in WAV, AIFF or DFF). Within one field the first value wins, with two exceptions on the bridge. The MP4 freeform atoms are taken in order, and so are an ID3 `TXXX`, a FLAC comment block and an Ogg FLAC stream's header packets, because the tag map keeps the last duplicate. **Ogg Vorbis and Opus still take that map's last value on the bridge.** **The bridge also skips an empty value, where the iOS app takes an empty first value as the field's (clean) answer**, so `ITUNESADVISORY=` followed by `ITUNESADVISORY=1` is explicit on the bridge and clean in the app. Neither difference is in the shared truth table (`explicit-verdict-cases.tsv`, below), which has no row with two values for one field. After trim and case-folding the value is explicit when it is exactly `1`, `4`, `true`, `yes`, `explicit` or `e`. `0`, `2`, `false`, `no`, `clean`, an empty value and `01` are not;
- a marker on the raw track title, before any display cleaning: `[E]`, `[Explicit]` or `[Explicit Version]` anywhere in the title, or a title that ends with `(Explicit)` or `(Explicit Version)`. The match is case-insensitive. The title is the title tag (`©nam`, Vorbis `TITLE`, ID3v2 `TIT2`) when one was read, and the filename stem (the name without its extension) when it was not. `[Clean]`, `(Clean)`, `[Clean Version]`, `(Clean Version)`, the word Explicit with no brackets, and a marker on the album title are not.

`ITUNESRATING` and `rating` are not read. A UPnP/DIDL row has no such tag and omits the field; the client applies the same title markers to the DIDL title. A row from a bridge that predates the field also omits it, and the client applies the markers to the raw wire title: the field being true, or a marker on that title.

- **Only `true` is meaningful.** The field is `omitempty`, so a clean track and a track from a bridge that predates the field look the same. Absence is not a claim about the title; the client still checks the raw title.
- **One truth table:** `explicit-verdict-cases.tsv` (55 rows; its header documents the format), the same in both repos: the iOS test folder holds the canonical copy and the bridge's `internal/manifest/testdata/` the other. Each side's test loads it and checks every row through its real helper: the value rule, the `rtng` rule, the field-name rule and the title-marker rule. A change to either copy is a change to both, in one Mirror-PR pair.
- **One set of M4A fixtures:** the app's 16 M4A fixtures (base64 in its `ExplicitAdvisoryFixtures.swift`) are the files in the bridge's `internal/manifest/testdata/m4a/`; both sides run their MP4 cases over the same bytes.
- **A clean answer from a partial read is not a "no".** In the iOS app, only an explicit verdict is written from a read that did not cover the whole tag: a clean field found before a cut says nothing about a field past it. For a file AVFoundation refuses, the app reads the parsed `TIT2` (the raw ID3, or the WAV/AIFF chunk) before the filename stem.
- **The iOS app applies it on every path:** SMB and on-device rows in its enrich (tags plus the raw title); bridge rows as `explicit == true || titleMarker(raw wire title)`, in both upsert branches, with the raw filename stem when the wire title is empty; UPnP and MPD-library rows as `titleMarker(raw title)`. Both sync paths store the raw title, so a one-shot pass on the device marks the rows synced before the verdict existed, with no network. It shows an Explicit badge beside the title in its track rows and Now Playing, and sets CarPlay's own indicator.
- A bridge at ExtractorVersion 23 re-extracts every file once. Tracks that a signal now marks explicit gain the key and advance `indexed_at`, so a delta sync pulls them; every other track re-extracts byte-identical and stays out of the delta, except SACD ISO virtual tracks, which re-expand on every ExtractorVersion bump. `ProtocolVersion` stays `1`. The widened rule (any signal, the title markers, a marker on the filename stem, and the first value of a FLAC or Ogg FLAC Vorbis comment) is part of that same version: nothing shipped at 23 before it. An app that predates the field consumes that delta without it, so the iOS app reaches back to a second fixed date (2026-10-07), once per bridge, as for `compilation`.

#### Sample kind — `sampleFormat` (additive; health key `sampleFormat`)

```json
{ "path": "Music/Artist/Album/01.wav", "codec": "WAV", "sampleRate": 96000, "bitsPerSample": 32, "isDSD": false, "sampleFormat": "float" }
```

`sampleFormat` (string, `omitempty`) says whether a PCM track's samples are integers or floating point, as the file's own header states it:

| Value | The header says |
|---|---|
| `"integer"` | a WAV whose format code is `WAVE_FORMAT_PCM`, or `WAVE_FORMAT_EXTENSIBLE` with the subformat GUID `KSDATAFORMAT_SUBTYPE_PCM`; an AIFF; an AIFF-C whose compression type is `NONE`, `twos`, `sowt`, `in24`, `42ni`, `in32`, `23ni` or `raw `; FLAC (an Ogg FLAC stream included) and ALAC, which are integer-only |
| `"float"` | a WAV whose format code is `WAVE_FORMAT_IEEE_FLOAT`, or `WAVE_FORMAT_EXTENSIBLE` with `KSDATAFORMAT_SUBTYPE_IEEE_FLOAT`; an AIFF-C whose compression type is `fl32`, `FL32`, `fl64` or `FL64` |

- **Absent means unknown, never integer.** The key is absent on every `isDSD: true` row (no PCM kind on a DSD row; a DSD source's PCM renditions carry their own, under Upscaling), on the lossy codecs (MP3, AAC, Vorbis, Opus), on a compressed WAV or AIFF-C (A-law, µ-law, ADPCM, GSM, IMA4, MPEG audio), on a WAV format code, an extensible subformat GUID or an AIFF-C compression type the bridge does not know (an extensible GUID is compared whole, so a subformat whose first two bytes are PCM's code, such as the Ambisonic B-format one, carries none), on a header the bridge could not read, on a UPnP-routed row (the bridge never reads its header), and on a row whose header the bridge has not read yet (below). A key the bridge does not send is never `null` or `""`.
- **A client must tolerate a value it does not know**: read it as unknown, and never refuse the row for it.
- **The other fields do not change.** `codec` stays `"WAV"` for a float WAV and `"AIFF"` for an `fl32` or `fl64` AIFF-C (clients match `codec` by equality), and `bitsPerSample` keeps the header's sample width, 32 or 64 for float.
- **Rows indexed before the field get it without a rescan, in one delivery.** Every start of a bridge that carries the field decides, without reading a file, each row its codec decides: a FLAC or ALAC row read from a file is `"integer"`, and a row whose codec holds no PCM kind is recorded as having none. The bridge then reads the header of each remaining WAV and AIFF row, the `fmt ` or `COMM` chunk and nothing past it, once at startup and again after each successful scan. None of this advances `indexed_at` before the health key appears (below), so the full sync a client makes then carries every kind it recorded. A kind the bridge records for a row after the key has appeared advances `indexed_at`, so a delta sync carries it: a file it could not read before, or a row an older bridge version wrote after a rollback (a kind that older version left on a row it rewrote for a changed file is cleared at the next start, and the row read again). A row whose header states none does not move. A row whose file has changed since its row was written stays absent until the scan that re-reads the file, whose delta carries it. A track indexed or re-read after the field exists carries its kind from that scan.
- **The health key `sampleFormat`** in `/v1/health.features` is advertised once every row that can have a kind has it: the bridge has decided each row its codec decides, and a header pass has gone through every WAV and AIFF row still undecided, to the end of the list. The bridge records that, so the key appears only after such a pass and stays from then on, across restarts; a pass a shutdown stops does not count. A file that pass could not read does not hold the key back: its kind reaches a client by a delta when a later pass reads it. The answer is cached like `firstIndexedAt`'s: once ready it stays for the process, a miss is rechecked, and a timeout is not stored as ready.
- `ProtocolVersion` stays `1`. Old apps ignore the field.

**What a client does with it**: it reads `sampleFormat` as a bridge row's sample kind (`"float"` as floating point, `"integer"` as integer, absent as unknown), and, once per bridge, makes the first sync after the key appears one paginated full sync (`limit` / `cursor`), so the rows it already holds receive the kinds the bridge recorded without advancing `indexed_at`; every kind after that arrives by a delta. A client that updates after the bridge, or a bridge that updates after the client, meets the key on that first sync either way.

#### DSD specifics

- `isDSD: true` tracks MUST set `sampleRate` to the DSD rate in Hz (e.g. `2822400` for DSD64, `5644800` for DSD128) and `bitsPerSample: 1`.
- `duration` is in seconds, regardless of format.

#### WavPack and Monkey's Audio — `WAVPACK`, `WAVPACK-LOSSY`, `WAVPACK-DSD`, `APE` (additive; health key `wavpackApe`)

A bridge that advertises `wavpackApe` in `/v1/health.features` indexes WavPack (`.wv`) and Monkey's Audio (`.ape`) files, and serves their rows **only to a request that declares the format** in `X-Bridge-Formats` (Client formats, below). It decodes neither: the bytes a client downloads are the file's own, and every fact below is read from the file's header and its APEv2 tag (its ID3v1 tag where it has none).

```json
{ "path": "Music/Artist/Album/01.wv", "codec": "WAVPACK", "sampleRate": 96000, "bitsPerSample": 24, "channels": 2, "isDSD": false, "sampleFormat": "integer",
  "correction": { "path": "Music/Artist/Album/01.wvc", "size": 8123456, "mtime": "2026-11-06T10:00:00.123456789Z" } }
```

| `codec` | The file | `bitsPerSample` | `sampleFormat` | `isDSD` |
|---|---|---|---|---|
| `"WAVPACK"` | a lossless WavPack stream, or a hybrid one beside its own correction file | the bits the header states (the bytes stored less the bits shifted out; 32 for float) | `"integer"`, or `"float"` for a float stream | `false` |
| `"WAVPACK-LOSSY"` | a hybrid WavPack stream without its correction file, or a stream without the extended bits its samples need: lossy, as an MP3 is | absent | absent | `false` |
| `"WAVPACK-DSD"` | WavPack 5's DSD | `1` | absent | `true`, and `sampleRate` is the DSD rate in Hz (`2822400` for DSD64), as for a DSF |
| `"APE"` | Monkey's Audio | 8, 16, 24 or 32 | `"integer"` below 32 bits; absent at 32, whose kind the header does not establish | `false` |

- `sampleRate`, `channels` and `duration` come from the header, `duration` through the plausibility gate below; it is absent when a WavPack encoder could not write the stream's length.
- A file whose header the bridge cannot read (one its reference decoder would refuse) is indexed by its name with no `codec` and no format facts, as any file its reader refuses is, and is held back by its extension all the same. So is one that ends inside its first audio block, or, for Monkey's Audio, before the end of what its header says lies ahead of its frames (the header, the seek table, which must name every frame, and the WAV header) or with no frame data after it.
- A stream whose samples need bits its main bitstream does not carry (a 32-bit integer stream that sends the bits it shifts out apart, or a float stream that sends its exponents, zeros or exceptions apart) is `"WAVPACK"` only while its block, or its correction file's, carries that extended bitstream. Without it the stream decodes lossy, as libwavpack's own test of a stream reports, and is `"WAVPACK-LOSSY"` with no `correction`.
- **`correction`** (object, `omitempty`) is a hybrid stream's correction file (`.wvc`), on a `"WAVPACK"` row alone: its manifest path (beside the `.wv`, in the same folder, the `.wv`'s name with the extension `.wvc` in any case), its `size`, and its `mtime`, encoded as the track's own `mtime` is. The correction file is a dependency of its row, never a track: no manifest row, tombstone or count names one, and a client fetches it by its path through `/v1/download` (or `/v1/read`), as it fetches the `.wv`. The bridge names one only when its first audio block is a correction block of this stream (the same first sample, block length and flags) and its last block ends the file at the stream's last sample, which a stream that states no length, or begins past its first sample, gives by its own last block; a hybrid stream beside no such file (none, another stream's, one cut short, not WavPack, one the bridge may not open or read) is `"WAVPACK-LOSSY"` with no `correction`. A correction file that appears, changes or goes changes its row as the `.wv` changing would, though the `.wv` did not change, so a delta sync carries the row's new state, and one the bridge may not read is asked again at every scan.
- **Any answer for the correction file's path but the file the row describes is a refusal of the lossless decode**: a `404` (the file went after the manifest the client holds was made, and the row becomes `"WAVPACK-LOSSY"` at the scan that sees it gone, which a delta carries), any other error (a file the bridge may no longer read: its permissions changed, which leaves its size and mtime, and the row, as they were), or a file whose size or mtime is not the row's (one the manifest does not describe). A client must not present the stream decoded without its correction file as lossless: it plays it as the lossy stream it is, or refuses, and its next sync brings the row's new state.
- `ProtocolVersion` stays `1`: the codecs are new values of an open string, and `correction` is optional.

#### Client formats — `X-Bridge-Formats` (additive; health key `wavpackApe`)

`X-Bridge-Formats` is a request header in which a client declares the formats it plays among those a bridge holds back from the apps that do not: a comma-separated list of tokens, each trimmed of white space and matched without regard to case, a token the bridge does not know ignored, several header lines adding up. The tokens are `wavpack` (`.wv`) and `ape` (`.ape`). A request with no header, or none naming a token the bridge knows, declares none: that is every app from before the tokens existed, and **no row, tombstone or count of those formats reaches it**.

A row is a request's by its **path's extension** (the last path element's part from its last dot, in any case), never by its codec: a `.wv` file whose header the bridge refused (no codec) and a `.wv` file an upstream UPnP server serves are held back alike.

Held to the formats the request declares, each response carrying `Vary: X-Bridge-Formats`:

- `GET /v1/manifest`, full, paged and delta: `tracks`, `total`, `enrichmentProgress.tracksTotal` and `.tracksEnriched` (`lastEnrichedAt`, a freshness stamp, is not), and a delta's `deleted`. `folders` is not: a folder is a directory the scan saw whether or not it holds tracks, so one holding only WavPack files is listed as a folder holding no audio always was.
- `GET /v1/health`: `scanState.tracksIndexed`, the count of the rows that request's manifest holds, and the tracks `scanState.pendingDeletions` counts, which are rows of that manifest (its folders are every folder, as the manifest's `folders` are).
- `GET /v1/search`: a track held back is no hit.
- `GET /v1/smart-playlists`: an item held back is left out of its family and the positions after it close up; a family left with no item is not sent, and the `christmas` family is not sent when what is left of it is below its floor (fewer than 15 tracks, or fewer than 3 albums and fewer than 3 artists).
- `GET /v1/playlist-files`: a line naming a track held back is unresolved, as it was for every app before the bridge indexed the format (the track had no row), and the album-folder rule counts only the folder's tracks the request takes. The feed's `version` names the declared formats.

Not held back:

- The filesystem views `/v1/list`, `/v1/stat`, `/v1/read` and `/v1/download`: they answer for a path, and list a `.wv`, `.ape` or `.wvc` file as its directory holds it.
- `/v1/lyrics`, `/v1/waveform` and `/v1/spectrum`: they answer for a path a client names.
- The documents a device writes, `/v1/playlists`, `/v1/favorites` and `/v1/history`: the bridge stores and returns what a device sent, a `.wv` path included, so a device that plays neither format reads such an entry and writes it back unchanged, and another device's entry survives it.
- The artwork and artist-image routes, keyed by an MBID or a version, never a path, and `GET /v1/events`, whose `library.changed` names no path.
- The DLNA listener's ContentDirectory offers neither format to any renderer: a renderer cannot declare one.
- The loopback track route at `mpd.loopbackBaseURL` (under `GET /v1/outputs`) serves the MPD beside the bridge a WavPack or Monkey's Audio track's file as it serves any track's, unaltered: MPD decodes it with its own plugins, and a client hands MPD only a track it was served. It serves a track's own file alone, never its correction file: MPD's WavPack plugin asks for that at the track's URL with `c` appended, which names no track, so by this route MPD decodes a `"WAVPACK"` row with a `correction` as its lossy stream, and the output reading judges it so (`source_lossy`). The bridge's own player (kind `bridge`) plays neither format (its `libraryScope`).

**Paging and deltas.** A manifest page cursor continues only the formats it was made for: a request that declares none gets the last path of its page, as it always did, and one that declares some gets an opaque token naming them. A cursor presented with other formats than its own is `410` `manifest_cursor_view`, and the client starts again from the first page, so a cursor never carries a client past rows its own formats hold and the other formats did not deliver. A playlist-files cursor made for other formats is `410` `playlist_files_stale`, as for any other version. A delta's `since` names no formats, so **a client records, for each bridge, the set of formats it declares there, and makes a full reconciliation whenever that set changes**: a full sync (paginated, `limit` / `cursor`), after which it holds exactly the rows that sync delivered. A format it adds (an app updated to one that plays it, or a bridge updated to one that indexes it) has rows indexed at times its delta cursor may already be past; a format it drops has rows the client already holds that no delta removes, since the bridge still holds them, so no tombstone names them, and a delta for the new set does not list them. The set a client declares to a bridge that does not advertise `wavpackApe` is empty, whatever the app plays, so that bridge's update to one that advertises it changes the set. Every change after that full sync reaches the client by a delta. A client that declares none may hold a row the bridge now holds back from it: an upstream UPnP server's track whose URL names a `.wv` or `.ape` file, which a bridge from before these formats indexed under that name and served to every app. A bridge that updates over such a row, or a tombstone of one, restarts its deletion journal, so every delta cursor from before the update answers `deltaIncomplete`, and the full sync that follows drops the row.

- `ProtocolVersion` stays `1`: the header is optional, and a request without it is served what a request was before the bridge indexed these formats.

#### Duration coverage (no new field; every PCM container since ExtractorVersion 11)

`duration` (seconds, omitted when unknown) was stamped for FLAC, DSF and
DFF from their sample counts, and for SACD virtual rows from the TOC; an
MP4 (ALAC / AAC), MP3, AIFF or WAV row carried none, and a client that
renders a duration-less row falls back to its file size. Since
ExtractorVersion 11 (the bridge release after v0.2.0) those four derive
it too — MP4 from the `mvhd` presentation duration, MP3 from a Xing /
Info / VBRI frame
count or, failing one, the first frame's bitrate over the audio byte span
(exact for CBR, the classic estimate for a header-less VBR file), AIFF
from COMM `numSampleFrames` over its rate, WAV from the `data` payload
over the fmt chunk's `nAvgBytesPerSec`. The AIFF and WAV values are
omitted when the audio payload does not fit the physical file (the DFF
rule below). The wire shape is
unchanged and `ProtocolVersion` stays 1: a pre-v11 bridge simply omits
the field for those rows, and a client keeps whatever fallback it had.

Since ExtractorVersion 25 an Ogg row derives `duration` too. Ogg FLAC takes
it from the STREAMINFO total sample count over the sample rate, the same
reading as a `.flac` file. Vorbis and Opus take it from the last page's
granule position; Opus subtracts the pre-skip and divides by 48 kHz. The
same plausibility gate applies. A Vorbis or Opus file whose last page does
not end the file (a truncated file) omits the field; a truncated Ogg FLAC
whose header pages survive keeps its STREAMINFO duration, as a truncated
`.flac` does. `ProtocolVersion` stays `1`.

**One plausibility gate applies to every duration the bridge stamps, and
it has BOTH ends.** A value is omitted below **0.1 s** as well as at or
past a week, so a `duration` that reaches a client is always within
`[0.1, 604800)` seconds — anything outside is ABSENT, never clamped to
the bound. The floor arrived one release after the ceiling
(ExtractorVersion 13, the bridge release after v0.2.0) because a forged
or broken header reaches absurdly SMALL as easily as absurdly large: an
MP4 `mvhd` declaring `timescale = 0xFFFFFFFF, duration = 1` is
2.3e-10 s, finite and positive and under a week, and a client renders
that as `0:00` rather than as the absence it actually is. Treat a
present `duration` as a real measurement and a missing one as "unknown,
use your own fallback"; there is no third state on the wire.

Since ExtractorVersion 14 a **UPnP-routed** row's duration passes the
same gate. Its value is the upstream server's DIDL-Lite `res@duration`
attribute, which is no more trustworthy than a file header —
`0:00:00.001` and `10000:00:00` are both well-formed DLNA durations —
and it previously reached the wire behind a `> 0` check alone.

#### DST-compressed DSDIFF (additive, since v1.10)

DST (Direct Stream Transfer, ISO/IEC 14496-3 Subpart 10) is the lossless
DSD compressor used by SACD rips inside `.dff` containers. Two additive
manifest fields carry it (`ProtocolVersion` stays 1; pre-v1.10 bridges
omit both and clients treat absence as before):

- `compression` (string, `omitempty`) — the DSDIFF `CMPR` compression
  name. Exactly `"DST"` for DST-compressed `.dff`; omitted for
  everything else. `codec` stays `"DFF"` for compressed and uncompressed
  DSDIFF alike (clients match `codec` by equality elsewhere), so this
  field explicitly identifies DST; `dffCompressionEvidence` below separately
  establishes raw eligibility. iOS maps `compression == "DST"`
  onto its canonical DST codec marker at its upsert chokepoint and
  decodes DST itself: a stereo DSD64 or DSD128 track (44.1 kHz family)
  with a library row is decoded on the phone into an uncompressed
  DSDIFF in the app's cache and played from there. Any other DST track
  (DSD256 and above, the 48 kHz family, multichannel, a folder-browser
  play) is refused with an honest error, before the download when its
  rate already rules it out (the iOS repo's `docs/DSTFeasibility.md`).
- `channels` (JSON integer, Go `*int`, `omitempty`) — the audio channel count (DSDIFF
  `CHNL` numChannels; 2 = stereo, 5/6 = multichannel SACD layouts).
  The DFF extractor populates it from positive parsed CHNL and FS values
  unless compression is classified as unknown. Malformed CMPR/PROP evidence
  can still retain earlier format facts; `unsupported` evidence does not erase
  them. Since ExtractorVersion 29 a validated DSF
  fmt channel type/count stamps its actual count too (invalid is absent, never 2).
  A SACD ISO virtual row carries `2`, and
  since ExtractorVersion 25 an Ogg FLAC, Vorbis or Opus row does too. A
  native FLAC and the other formats omit it. A nil pointer omits the key,
  never emits null; a non-nil pointer is emitted even if its value is zero.
  Absence means unknown, never an assumed stereo count. `ProtocolVersion` stays `1`.

Since ExtractorVersion **29**, `dffCompressionEvidence` is an optional JSON
string (Go string with `omitempty`): omitted when empty, never null or an empty
string on the wire. Non-DFF tracks omit it. Its exact lowercase tokens are
`raw`, `missing`, `unsupported`:
`raw` only for a structurally valid single PROP with one `CMPR=DSD `;
`missing` when CMPR is absent; `unsupported` for DST, unknown or short CMPR,
duplicate/conflicting CMPR, multiple PROP or malformed properties, including
malformation after otherwise valid raw evidence. Since ExtractorVersion **30**,
a later duplicate PROP cannot erase the first parsed PROP's format facts;
compression evidence remains `unsupported`. An absent field from an older
bridge means missing evidence, never raw. An unknown token remains unknown,
never raw or another known token. Full and delta manifests carry the
same stored value. The stale-extractor scan backfills unchanged files and emits
the changed rows; the next unchanged scan emits no delta.

DST rows are TYPED like any other DSD row: `isDSD: true`,
`sampleRate` = the DSD rate, `bitsPerSample: 1` — all stamped together
with `compression` in one extractor commit (a half-stamped row would
re-open the DIDL `<res bitsPerSample>` renderer silent-decline class the
`!IsDSD` co-gate exists for). `duration` is exact, derived from the DST
chunk's `FRTE` header (`numFrames / frameRateHz` — the DSDIFF 1.5 spec
fixes DST at 75 frames/s; the extractor honours the stored value)
without decoding anything; uncompressed DFF likewise gains `duration`
(net-new in v1.10) from the declared `DSD ` payload size + `CHNL` +
`FS`. The uncompressed duration is omitted when the declared payload
does not fit inside the physical file (`payload offset + declared
size > on-disk bytes` — a truncated file must not report a duration
for audio it doesn't hold); typing itself still lands.

Serving is unchanged and bit-exact: `/v1/download` + the DLNA
`/dlna/file/...` handler ship DST `.dff` bytes verbatim (a DST-capable
renderer decodes for itself). The bridge's analysis pipeline keeps its
DSD exclusion — DST is skipped by the same `.dff` extension gate as
uncompressed DSDIFF.

### SACD ISO expansion (additive, since v1.11)

A scanned `.iso` SACD disc image expands into one VIRTUAL track row per
stereo track; the container itself gets no row and no new wire field
exists (`ProtocolVersion` stays 1 — virtual rows are ordinary manifest
rows whose `path` carries the pinned grammar below).

**The virtual-path grammar is a PINNED cross-repo contract** (the iOS
mirror is `SACDVirtualPath.swift`; the bridge implementation is
`internal/manifest/sacd.go` — both sides must parse the SAME shapes;
otherwise deletion membership and client classification drift):

```
<container path ending .iso>/st/<NN>.dff
```

- `st/` is the stereo area — the only area minted in v1. `mc/`
  (multichannel) is RESERVED: both sides recognize the shape, neither
  mints it.
- `<NN>` is the 1-based track index: zero-padded two digits for 1–99
  (`01`…`99`), unpadded for 100–255 (`100`…`255`). Nothing else parses
  (`1`, `00`, `001`, `256` are not virtual indexes).
- The `.iso` suffix matches case-insensitively; path ordering is never
  a sort key.

Virtual rows are fully TYPED SACD DSD: `codec: "DFF"`,
`compression: "DST"`, `isDSD: true`, `sampleRate: 2822400`,
`bitsPerSample: 1`, `channels: 2`, plus TOC-derived tags (track/album
titles + performer from the disc's own text banks, `duration` from the
TRL2 timecode spans — normative, gaps excluded), `trackNumber` (the
area's continuous display number), `discNumber` (the album-set
sequence), and the container's `size`/`mtime` as the row's identity
stat. Non-SACD `.iso` files, plain-DSD (non-DST) areas, and
multichannel-only discs contribute NO rows.

**The bridge never demuxes server-side.** Clients that play a virtual
track fetch the CONTAINER's bytes over the ordinary ranged
`/v1/read` and demux the track's sector window themselves (the iOS
materializer). `/v1/read`, `/v1/download`, `/v1/stat` etc. on a
VIRTUAL path answer the standard `404 not_found` — the path resolves
but no file exists there — and the DLNA `/dlna/file/...` handler 404s
the same way, which is the intended baseline (a renderer cannot fetch
a virtual track). Lifecycle follows the container: removal reaps the
virtual rows through the ordinary missing-count threshold (journaled —
delta clients see tombstones), and a re-authored image re-expands with
superseded rows retired immediately.

### `POST /v1/upscale` (additive, since v1.2)

Hands a track or folder to the long-lived transcode worker pool inside `bridge serve` for offline PCM upscaling. Companion to the CLI `bridge upscale` command — same engine, different lifetime.

**Authentication**: standard `Authorization: Bearer <token>` (same rule as every other `/v1/*` endpoint except `/v1/health`).

**Request body** (`application/json`):
```json
{ "path": "Artist/Album/01.flac" }
```

`path` is a library-relative path. May reference a single track file or a folder; the handler stat()s to decide. Folder requests recursively enqueue every regular file under the folder; the per-track eligibility gate (PCM, source rate < target rate, no fresh sidecar already cached) runs inside the enqueuer and silently rejects ineligible candidates.

`kind` (additive, optional, case-insensitive) selects the rendition family; omitted means `"upscale"`:

| `kind` | Family minted | Sources admitted | Gate (`/v1/health.features`) |
|---|---|---|---|
| `"upscale"` | `upscaled-v2-<rate>-<bits>` | lossless PCM below the target | `upscaleEnabled` |
| `"optimize"` | `optimized-v2-<44100\|48000>-16`, or `optimized-dsd-v2-<44100\|48000>-16` for a DSD source | lossless PCM above the CarPlay floor; **DSD (DSF / DFF) when `dsdRender` is advertised** | `carPlayOptimize` |
| `"pcm"` | `pcm-v2-<176400\|192000>-24` | **DSD only** — the faithful tier for a wired DAC that cannot take the file's DSD rate; a non-DSD source is silently ineligible | `dsdRender` |

An unknown `kind` is `400 bad_request`. A kind whose gate is off answers `503 upscale_disabled` **before the path is resolved** — a client asking for `"pcm"` on a bridge that does not advertise `dsdRender` gets the same 503 for a real path and a nonexistent one, never a 404 that would say whether the path exists. The DSD tiers are documented under [Upscaling](#upscaling-offline-pcm-variants-additive-since-v12).

**Response** — happy path / partial-success (`202 Accepted`, JSON):
```json
{ "enqueued": 12, "rejected": 3, "eligible": 15, "queueFull": true }
```

| Field | Meaning |
|---|---|
| `enqueued` | Jobs the worker pool accepted onto its queue. |
| `rejected` | Candidates the handler considered but didn't queue (queue full + ineligible + missing on disk). Omitted from the wire when zero. |
| `eligible` | Total regular files the handler considered (folder walk surface, or 1 for a single-track request). Omitted when zero. |
| `queueFull` | `true` iff at least one rejection was specifically due to queue capacity. iOS surfaces this in a toast so the user knows to retry; ineligibility / missing-source rejections don't flip the bit. Omitted when false. |

**Response** — feature disabled (`503 Service Unavailable`, JSON):
```json
{ "error": "upscale_disabled", "message": "upscaling is not enabled on this bridge" }
```
Returned when:
- `cfg.Upscale.Enabled == false` in `bridge.yaml`, OR
- the bridge has no usable `sox` right now (graceful degradation — same wire code, operator privacy). This is the live gate `/v1/health.upscaleEnabled` reports, never a verdict taken at startup: see "Feature gate semantics" under "Upscaling (offline PCM variants)".

**Response** — every candidate bounced queue-full (`503 Service Unavailable`, JSON):
```json
{ "error": "queue_full", "message": "transcode worker queue is full; wait for current conversions to finish" }
```
Distinct from `upscale_disabled`. The pool's queue cap is operator-tunable via `cfg.Upscale.QueueCap` (default 5000).

**Other error codes**:
- `400 bad_request` — body isn't valid JSON, `path` is empty, or path traversal (`..`) attempted.
- `404 not_found` — path doesn't resolve under any library root.

**Idempotency**: the worker pool dedups jobs on `(source_path, variant_id)`. A duplicate request while a job is queued or running is a silent no-op (still counted in `enqueued`); the iOS app can mash "Generate" without server-side duplicate work.

**Asynchronous completion**: the response returns as soon as the jobs are queued. iOS discovers completed variants via the next `/v1/manifest` sync (which advertises the new `Track.variants` entries). For pool-level visibility while jobs are in flight (queue depth, lifetime totals, failure counts) the companion `GET /v1/upscale/stats` endpoint described below serves operators and third-party tooling; for per-track completion the manifest is still the authoritative signal.

### Batched upscaling (additive; `operatorDrivenUpscale`)

Where `POST /v1/upscale` enqueues one track or one folder and answers with a count, the batch surface **enrols a path into a tracked batch** the operator can watch and cancel. The two endpoints that change a batch (`POST /v1/upscale/batch`, `DELETE /v1/upscale/batches/{id}`) answer `503 upscale_disabled` when upscaling is not active (the flag off, or no usable `sox` right now: the same live gate as `POST /v1/upscale`), and `403 demo_read_only` on a demo bridge. The list (`GET /v1/upscale/batches`) is a read of work already done, so it answers with upscaling off and on a demo bridge alike, as `/v1/download?variant=` does (see "Feature gate semantics" under "Upscaling (offline PCM variants)").

Gate on the **`operatorDrivenUpscale`** feature flag: it is present only when upscaling is active **and** a batch coordinator is wired, which is exactly the condition under which the two that change a batch do anything. A bridge without the flag either lacks the routes entirely or would answer those two with `503`.

**`POST /v1/upscale/batch`** — enrol a path.

```json
{ "path": "Artist/Album", "kind": "upscale", "targetRate": 192000, "targetBits": 24 }
```

`path` is library-relative; `""` or `"."` means the whole library. `kind` is `"upscale"` (the default when omitted), `"optimize"`, or `"pcm"` (additive; gated on `dsdRender` — `503 upscale_disabled` on a bridge that does not advertise it) — for `optimize` and `pcm`, **`targetRate` / `targetBits` are ignored**: the coordinator derives a family-preserving target per track (16/44.1 or 16/48 for `optimize`, where a DSD source under `dsdRender` lands in its compact `optimized-dsd-` tier; 24/176.4 or 24/192 for `pcm`, whose walk SKIPS every non-DSD file — a mixed FLAC + DSD album renders its DSD tracks and never aborts). Omitting the target fields (or sending `0`) means "use the bridge's configured default"; **`0` is the sentinel, and only `0`** — an out-of-range non-zero value is `400 bad_request`.

**Response** (`202 Accepted`):

```json
{
  "batchID": "…uuid…", "path": "Artist/Album",
  "targetRate": 192000, "targetBits": 24,
  "totalFiles": 120, "alreadyCovered": 40,
  "projectedSizeBytes": 8100000000, "availableBytes": 240000000000,
  "enqueuedCount": 80
}
```

**Response** (`507 Insufficient Storage`): the disk pre-flight refused. Body carries `{error, projectedBytes, requiredBytes, availableBytes}` so a client can say *how much* is missing rather than "it failed".

Other errors: `400 bad_request` (malformed JSON, path traversal, out-of-range target).

**`GET /v1/upscale/batches?limit=<int>`** — recent batches, newest first. `limit` defaults to `100` and is accepted only in `1…500`; anything else **falls back to the default rather than erroring**, because this is a dashboard read where a bad query string should not blank the page.

```json
{
  "batches": [
    { "id": "…uuid…", "path": "Artist/Album",
      "targetRate": 192000, "targetBits": 24, "status": "running",
      "totalFiles": 120, "processedFiles": 61, "failedFiles": 0,
      "skippedFiles": 2, "createdAt": 1756800000, "updatedAt": 1756801234 }
  ],
  "generatedAt": "2026-09-02T10:00:00Z"
}
```

`skippedFiles` and `error` are `omitempty`. `createdAt` / `updatedAt` are Unix seconds.

`status` is `pending`, `running`, `completed`, `failed`, `cancelled` or `interrupted` (the bridge stopped while the batch ran). A batch ends `cancelled` when it is cancelled (`DELETE` below), and when files it queued were dropped because their kind was switched off (or lost its tool) before a worker reached them (see "Feature gate semantics" under "Upscaling"): `processedFiles` and `failedFiles` then count only the files that ran, `totalFiles` keeps every file, and `error` says how many were not rendered. `ProtocolVersion` stays `1`.

**`DELETE /v1/upscale/batches/{id}`** — cancel a batch. `{id}` is the `batchID` from the submit response. `204 No Content` on success; `400 bad_request` if `{id}` is not a UUID. Cancelling is idempotent at the wire level — a batch that has already finished still answers `204`.

### `DELETE /v1/upscale/variants` (additive; `deleteVariants`)

Deletes cached variant sidecars and their rows. Gate on the **`deleteVariants`** feature flag — present only when upscaling is active and a deleter is wired. Three mutually-exclusive scopes:

| Query | Scope |
|---|---|
| `?path=<rel>` | the variants of one exact source track |
| `?prefix=<rel>` | every variant under a path prefix |
| `?confirm=true` | **every variant on the bridge** |

**The unscoped shape requires `confirm=true` explicitly** — an operator or script must opt in to deleting everything, and a bare `DELETE /v1/upscale/variants` is `400 bad_request` rather than a wipe. Sending both `path` and `prefix` is also `400`.

`&kind=` narrows any of the three scopes to one family: `upscale` (`upscaled-`), `optimize` (`optimized-`, which includes the DSD compact tier `optimized-dsd-`), or `pcm` (`pcm-`). Omitted or empty means every family; any other spelling is `400 bad_request`.

**Response** (`200 OK`): `{"deletedCount": 12, "freedBytes": 1610612736, "deletedPaths": ["…"]}`.

**Response** (`404 variant_not_found`): the `deleteVariants` capability is absent (upscaling is not active, or this bridge has no variant deleter wired). Clients should gate on that flag rather than probing.

**Partial deletes are not rolled back.** Each (unlink, row-delete) pair is idempotent, and the `bridge upscale --gc` sweep plus the integrity watcher reap anything left behind — so a `500 internal` mid-way means "some were deleted", not "none were".

### `GET /v1/renderers` (additive; `rendererDiscovery`)

Gate on the **`rendererDiscovery`** feature flag — present only when the DLNA server is enabled and the discovery client is wired; without it the route answers `404 not_found`. The endpoint exposes the bridge's SSDP MediaRenderer cache — the DLNA devices it can see on the LAN, so a phone that cannot run its own discovery (iOS Local Network permission, a filtered AP) can still list them.

```json
{
  "renderers": [
    { "udn": "uuid:…", "friendlyName": "Living Room",
      "manufacturer": "Chord", "modelName": "2go",
      "controlURL": "http://192.168.0.62:8200/AVTransport/control",
      "eventURL": "…", "renderingControlURL": "…",
      "sinkProtocolInfos": ["http-get:*:audio/flac:*"],
      "lastSeenAt": "2026-09-02T10:00:00Z" }
  ]
}
```

`renderers` is always an array, never `null`. `manufacturer` / `modelDescription` / `modelName` / `eventURL` / `renderingControlURL` / `sinkProtocolInfos` are `omitempty`.

**Response** (`404 not_found`): renderer discovery is not enabled on this bridge. Gate on the `rendererDiscovery` feature flag.

### `GET /v1/outputs` (additive; `localOutputs`)

Gate on the **`localOutputs`** feature flag. It sorts between `keyTempo` and `loudness`, and it is present while either of two gates holds. The MPD gate: `output.mpd` resolves on and this bridge is running on Linux. `on` resolves on even when the daemon is down. `auto` (the default, and the empty value) resolves on when a configuration was read or a daemon greeted. `off` does not. Off Linux the MPD gate is shut even when the config says `on`: the readers refuse the host. The player's gate: the bridge's own player is enabled (`output.player.enabled`, in a player block that is valid) on a bridge that runs on Linux and is not public, its OpenHome port is not one `bridge serve` already binds, and `bridge serve` holds its data directory's lock. `bridge serve` decides it when it starts, so a change of `output.player` applies at its next start; it probes, dials and starts nothing. `ProtocolVersion` stays `1`.

**`bridgeOutput`** (additive) sorts between `bridgeDSDChoice` and `carPlayOptimize`, and it is present exactly while the player's gate holds: this bridge lists its player as an element of kind `bridge` (**The `bridge` object**, below) whenever the player has an identity. A bridge that advertises `localOutputs` without `bridgeOutput` lists MPD's outputs alone, or is older than the element; one that advertises `bridgeOutput` and lists no element of kind `bridge` has a player with no identity yet.

Without `localOutputs` the route answers `404` `local_outputs_not_supported`. With it, the route is bearer-authenticated like the other library routes and returns one snapshot of the outputs on this box: the MPD and DAC elements while the MPD gate holds, then the element of the bridge's own player while the player's gate holds and the player has an identity. The MPD elements may be a fraction of a second old; the player's element is read afresh at every request. It is not a live meter, and it never changes playback. While the MPD gate is shut nothing is asked of MPD: with `off`, or off Linux, nothing is probed or dialled, and with `auto` the gate's own detection may run as it does for `/v1/health`, and no session is dialled after a miss. With both gates open, a failure of the MPD elements is the answer's: `500`, with no element of the player's either.

`kind` is an open string. This bridge sends `mpd` and `bridge`. A client ignores an output whose `kind` it does not know, so a later kind is not a breaking change.

```json
{
  "outputs": [
    {
      "id": "…",
      "kind": "mpd",
      "player": { "software": "volumio", "version": "4.119" },
      "mpd": {
        "port": 6600,
        "addresses": ["192.168.1.42"],
        "version": "0.24.0",
        "state": "play",
        "reachableFromLAN": true,
        "loopbackBaseURL": "http://127.0.0.1:7791"
      },
      "dac": {
        "card": 5,
        "id": "Audio",
        "name": "iFi (by AMR) HD USB Audio",
        "usbId": "20b1:3009",
        "isMPDsOutput": true,
        "capabilities": {
          "maxPCMRate": 384000,
          "pcmBitDepths": [16, 24, 32],
          "nativeDSD": true,
          "nativeDSDRates": [2822400, 5644800],
          "dsdFormats": ["DSD_U32_BE"]
        }
      },
      "pathRules": [
        {
          "root": "Music",
          "stripBridgePrefix": "Music/",
          "prependMpdPrefix": "",
          "state": "proven",
          "checked": 20,
          "found": 20
        }
      ]
    },
    {
      "id": "bridge:7d444840-9dc0-11d1-b245-5ffdce74fad2",
      "kind": "bridge",
      "player": { "software": "bridge", "version": "0.2.3" },
      "dac": null,
      "pathRules": [],
      "bridge": {
        "openHome": {
          "udn": "uuid:7d444840-9dc0-11d1-b245-5ffdce74fad2",
          "endpoints": ["192.168.1.42:7792"]
        },
        "state": "stopped",
        "reason": null,
        "lastError": null,
        "libraryScope": "self",
        "fixedVolume": true,
        "codecs": ["flac", "wav", "aiff", "alac"],
        "dsdMode": "off",
        "allowDoP": false,
        "timeSeek": { "pcm": "supported", "dsd": "unsupported" }
      }
    }
  ]
}
```

A kind `mpd` element has every key but the additive `mpd.loopbackBaseURL`. A list is `[]`, never `null`. `dac` is `null` when the element names no card. There is still one element then, so a bridge whose MPD gate holds and has no card does not answer `outputs: []`. A bridge whose `localOutputs` is the player's gate alone answers `outputs: []` while its player has no identity (below); a client reads an empty list as no outputs. `mpd` is present for kind `mpd` and omitted for any other kind. A client decodes `mpd` as optional, so the bridge's own player (kind `bridge`) is listed without one. `bridge` is present for kind `bridge` and omitted for any other kind, so a kind `mpd` element is what it was before the player was listed. When MPD's device does not resolve to one card, each candidate card is its own element of `outputs`: the same `mpd` and `pathRules`, a different `id` and `dac`. The player's element comes after MPD's.

The `id` of a kind `bridge` element is `bridge:` and the player's UUID (**The `bridge` object**). The `id` of a kind `mpd` element is the hex SHA-256 of the bridge identity, a newline, the MPD endpoint, a newline, the card's ALSA id (the id string in `/proc/asound/cards`, for example `A20`), a newline, and its USB id (`vendor:product`). The bridge identity is the hex SHA-256 of the data directory, the same directory the DLNA UDN is derived from, without the friendly name. The TLS certificate and the library name are not inputs: a renewing certificate and a rename keep the id. The card index is not an input either: it changes when a DAC is replugged or the box reboots, and the app remembers an output by this id. A null `dac` uses an empty ALSA id and an empty USB id. The same data directory, endpoint, ALSA id and USB id keep the same id across restarts. Two cards do not share an id.

`player.software` is `volumio`, `moode`, `mpd`, or `""` when the box is none of those, for kind `mpd`, and `bridge` for kind `bridge`. `player.version` is that player's version: for kind `bridge`, the bridge's own (`/v1/health`'s `serverVersion`).

`mpd.port` is the TCP port in the endpoint. A socket endpoint uses the `port` from `mpd.conf`, or 6600. `mpd.version` is the daemon's greeting, and `""` when the daemon is down. `mpd.state` is `play`, `pause`, `stop`, or `unknown` when `status` did not answer; a daemon that is down is `unknown` and still `200`.

`mpd.addresses` are the LAN addresses, from the same set `/v1/health` and mDNS advertise, on which a short dial of that port reads `OK MPD`. Loopback is never listed, and neither is a link-local address (`fe80::/10`, `169.254/16`) or a hostname. A socket-only or loopback-only daemon has `addresses: []` and `reachableFromLAN: false`. The app matches a picker row to this box by the resolved IP, never by host text.

`mpd.loopbackBaseURL` (additive) is the base URL of the bridge's loopback track route, `http://127.0.0.1:<port>` (7791 unless `output.loopbackPort` names another), present only while that route is serving and absent otherwise, an older bridge included. The route serves this bridge's own tracks over plain HTTP on 127.0.0.1 and ::1 and on no other address, with no authentication and no SSDP. Those limits keep it off the network, but they do not authenticate the caller. A track id is no secret, since it is derived from the track's path (below), so any process on this box can fetch any track whose path it knows or can guess, as this box's MPD does. It serves while `output.mpd` resolves on (the MPD gate behind `localOutputs`; the player's gate starts and serves nothing here), whether or not the DLNA server is enabled, and asks on every request, so a URL the app handed MPD earlier is refused once `output.mpd` no longer resolves on. For one of this bridge's tracks that MPD's database cannot play by path (the root's rule is not `proven`, or `find` misses the track), the app hands this MPD `<loopbackBaseURL>/dlna/file/<trackID>`. It never fetches that URL itself and never hands it to an MPD on another box. `<trackID>` is the DLNA listener's track id: the first 16 hex digits of the SHA-256 of a NUL byte followed by the track's `path` as `/v1/manifest` sends it. The bytes are the file's, unaltered, and a range request is answered `206`. The route answers `GET` and `HEAD` of one track id, and only for a file that, its links resolved, lies inside a library root. It lists nothing and serves no rendition and no track proxied from an upstream server. Anything else is refused with `{"error": code, "message": …}`: `403 loopback_only` (the request did not come from loopback), `403 loopback_host_only` (its `Host` is not `127.0.0.1`, `[::1]` or `localhost`, with any port or none), `403 forwarded_request` (it carries `Forwarded`, `X-Forwarded-For`, `X-Forwarded-Host` or `X-Real-IP`), `404 not_serving` (`output.mpd` does not resolve on now), `404 not_found` (no track with that id, or a path below one), `404 not_a_file`, `403 outside_library`, `405 method_not_allowed` and `500 internal`. These belong to the loopback route, not to `/v1`, so the error table below does not list them.

`dac` is the card MPD's enabled ALSA output names when that device resolves to exactly one card, and `isMPDsOutput` is then `true`. `hw:N`, `hw:N,D`, `hw:CARD=ID`, `hw:CARD=ID,DEV=D`, and the same forms with `plughw:`, name that card directly. Any other device string is a PCM name. It is looked up in `/etc/alsa/conf.d/*.conf` and then `/etc/asound.conf`. A PCM name defined more than once is not resolved. A `pcm` stanza that is not `pcm.NAME { … }` or `pcm.!NAME { … }` makes the file unresolved. `slave.pcm` (the dotted key, or a `slave { pcm }` block) is followed through `type empty` and `type plug` only, at most 8 hops, until a `type hw` with a `card` id or index. A slave that contains `:` is that device string, not a PCM whose name is the string. A `ctl` block and a `defaults` assignment beside the PCM blocks are ignored. Inside one `pcm.NAME` block, `@args`, `@func`, a `$` variable, or a nested block this reader does not model makes that name unresolved and leaves the rest of the file in force. A `ctl` or `defaults` block is skipped, directives inside it included. `@hooks`, `@args`, `@func` or an include at the top level, and a file that does not parse, make the whole configuration unresolved. A file that is present but cannot be read, or that does not parse, makes the whole configuration unresolved: the other files are not used. A missing file does not. A quoted string accepts `\"`, `\\` and `\'` only; any other escape makes the file unresolved. A chain through anything else (`dmix`, `softvol`, `rate`, `route`, `multi`, another plugin, a hook, an include), a repeated `type`, `card`, `device` or `slave` in one block, a cycle, a longer chain, a file the reader cannot parse, or a missing file does not resolve. When it does not resolve, each USB card is listed with `isMPDsOutput` null. When several devices resolve to several cards, those cards are listed with `isMPDsOutput` null. `isMPDsOutput` is `true` or `null`, never `false`. `usbId` is `vendor:product` or `""`.

`capabilities` come from every playback altset of that card's PCM device, not from the running `hw_params`. `maxPCMRate` and `pcmBitDepths` count only PCM formats (`S` or `U` plus a bit depth). A native DSD rate is the altset's frame rate times the format's width: `DSD_U32_*` ×32, `DSD_U16_*` ×16, `DSD_U8` ×8. A DSD format of another width is listed in `dsdFormats` and adds no rate.

`pathRules` has one element per library root, never per track, for kind `mpd`. A kind `bridge` element's `pathRules` is `[]`: path rules map this bridge's paths onto MPD's, and are inapplicable to kind `bridge`. `state` is `proven` (the root is MPD's music directory, or lies under exactly one top-level entry of it, and every sampled track was found), `mismatch` (that match, and a sample's lookup answered that the file is not there), `unproven` (no single match), or `unchecked` (a match, and no connection, no tracks, or a lookup that returned an error). An error is not evidence the file is missing. `checked` and `found` are those counts, at most 20. `stripBridgePrefix` and `prependMpdPrefix` are filled for `proven`, `mismatch`, and `unchecked` when `os.SameFile` matched, and empty for `unproven`. The client applies them only when `state` is `proven`. It does not re-derive the prefixes. A multi-root library stores `filepath.Base(root)/` in front of each path within that root, and that string is `stripBridgePrefix`. A single-root library stores paths with no root-basename prefix, and `stripBridgePrefix` is empty.

**Response** (`404 local_outputs_not_supported`): local outputs are not enabled on this bridge: neither the MPD gate nor the player's holds. Gate on the `localOutputs` feature flag.

#### The `bridge` object (kind `bridge`)

An element of kind `bridge` is this bridge's own player. It is listed while the player's gate holds (`bridgeOutput`) and the player has an identity: a `player-uuid` in the data directory that holds one UUID, which the player's first start makes, or `bridge output dac bind`. Before the player has one, and while `bridge serve` does not hold its data directory's lock (that file is then another serve's player's), there is no element, and the answer may be `200` with `outputs: []`. Listing the player never makes or changes its identity.

Its `id` is `bridge:` and the player's UUID, the one its OpenHome UDN carries; it is no reading's id, and `GET /v1/outputs/{id}/reading` answers it `404` `output_not_found`. `mpd` is absent. `dac` describes the one card resolved for the player's boot binding: `card`, its current ALSA `id`, its short `name`, its observed `usbId` (`vendor:product`), and `capabilities` from the bound PCM device's playback altsets. A port binding reports the model currently at that port. No USB serial or port path is included: each occurrence of the resolved unit's serial or anchored USB port path inside `name` or `id` is replaced with `[redacted]`. Capability lists (`pcmBitDepths`, `nativeDSDRates`, `dsdFormats`) are always arrays, `[]` when empty. `dac` is `null` while the player is unavailable, before the first hotplug snapshot, when that snapshot is stale or names another binding, when the binding does not resolve to exactly one available card, when the unit's card, identity or readable USB enumeration number changes across the `/proc` reading (or cannot be established on both sides), or when the stream cannot be read whole within the read deadline or has no playback altsets. Identity observations bracket the `/proc` read to avoid mixing identical units during a replug. Concurrent callers share the one in-flight read, each waiting at most 500 ms or its own earlier deadline; a caller timing out receives `dac: null` and does not release the slot while that read still runs. The shared read has its own 500 ms deadline, independent of caller cancellation. Its completion or panic releases the slot for a later request. `isMPDsOutput` stays `null` for kind `bridge`; it does not make the element an MPD candidate. The player state and DAC are read moments apart and can disagree briefly around a hotplug. `pathRules` is `[]`, inapplicable to kind `bridge`. Every baseline member of `bridge` is present: `openHome`, `state`, `reason`, `lastError`, `libraryScope`, `fixedVolume`, `codecs`, `dsdMode`, `allowDoP`. The additive `dsdPlayback`, `dsdDAC`, `playback` and `timeSeek` objects are optional: `dsdPlayback`, `dsdDAC` and `playback` with the absence rules below, `timeSeek` with its own (**`timeSeek`**, below).

**`openHome`** is the player's OpenHome Source while `output.player.openhome` was on when `bridge serve` started and the Source listens on at least one LAN address, and `null` otherwise. `udn` is `uuid:` and the player's UUID, as the Source's description and its SSDP advertisements name it. `endpoints` are the host and port of each LOCATION the Source advertises: one per LAN address it listens on, each with its own port when `output.player.openhomePort` is `0`, in address order, written as a URL's authority writes them (an IPv6 host in brackets, its zone percent-encoded: `[fe80::1%25eth0]:7792`). **A client correlates a discovered Source with this element only when the UDN matches and the host and port of the Source's LOCATION are one of `endpoints`**: SSDP carries the UDN in clear, and any host on the LAN can advertise it with a LOCATION of its own.

**`state`** is `stopped`, `playing`, `paused` or `unavailable`, and **`reason`** is a word while `state` is `unavailable`, `null` otherwise. The reason is the first of these that holds, in this order:

| `reason` | The player is unavailable because |
|---|---|
| `not_configured` | no DAC is bound: `output.player.device` names no binding |
| `config_invalid` | `output.player.pauseReleaseSeconds` is outside the 1 s to 10 min the player takes |
| `starting` | its start has not finished |
| `start_failed` | its start ended with no player running: it failed (its storage refused, say), or serve stopped during it |
| `closed` | it has shut down, or ended |
| `output_unknown` | it has heard nothing of its DAC yet |
| `disabled` | `output.player.enabled` was turned off while `bridge serve` runs |
| `binding_changed` | `output.player.device` names another DAC than the one it started with |
| `device_missing` | no card the binding names is there |
| `device_ambiguous` | two or more cards the binding names are there, or one beside a card whose identity cannot be read |
| `endpoint_missing` | the DAC is there with no playback stream at the bound PCM device |
| `binding_invalid` | the binding cannot be resolved as it stands (a port binding whose controller is gone, say) |
| `identity_unsupported` | the cards' identities cannot be read at all |
| `identity_transient` | the kernel is adding or removing a card the binding may name |
| `identity_incomplete` | the listing of the cards was cut short; or, under a port binding, the USB device listing could not be read whole and lacks the bound controller, or no card is readable at the bound port beside a card whose port path could not be read |
| `output_unavailable` | its DAC is unavailable for a reason this table does not name |
| `maintenance` | maintenance holds it |
| `release_unconfirmed` | the release of its DAC was not confirmed in time, and it opens nothing until it is |

When none holds, `state` is the transport's: `playing` (a track that is starting included), `paused` or `stopped`, and while the player releases its DAC, what follows the release. The admin console's test tone, which the operator plays through the player's DAC, is no transport: the tone itself changes neither `state` nor `playback`, and while it holds the DAC `PUT /v1/outputs/{id}/dsd` answers `409` `playback_not_stopped`. A play ends the tone, and `state` reads that play from its start, before the tone has let the DAC go.

**`lastError`** is `device_busy` while the last attempt to play (a start, or a resume after a pause let the DAC go) failed because another process holds the DAC, MPD most often, and no later attempt has succeeded; `null` otherwise. It is independent of `state`: a busy start leaves the player `stopped`. The next attempt replaces it, whichever way it goes.

**`libraryScope`** is `self`: the player plays this bridge's own tracks, the ones it would not refuse as `not_indexed` (no row of the library's index has it), `routed` (an upstream server's track), `outside_library` (a file outside every library root configured now) or `unknown_container` (a WavPack or Monkey's Audio file, by its path, the reason the player's decoders give content they cannot open: it decodes neither, and `codecs` below names neither). An OpenHome controller queues one by the URI the player's Source takes in an Insert, `http://<host>:<port>/dlna/file/<id>`: a host this bridge advertises, the DLNA listener's port, and the track's DLNA id (B470 PR 5a4); an Insert of a track the player refuses is answered `600`.

**`fixedVolume`** is `true` while the player has no volume control (`output.player.mixer` none, the one this release takes): the DAC receives the file's own level. **`dsdMode`** is the choice word that applies to the DAC the player's DSD set was computed for (`dsdDAC`, below): `auto`, `native`, `dop`, `convert` or `off`, the DAC's own choice, or the bridge's default for a DAC with none (`auto`, or `off` where an explicit opt-out was migrated). It is `off` while no set is published for a DAC: before the player is ready, while no DAC is bound or available, and while the player's DSD state does not read, which refuses every rate. **`allowDoP`** is whether DoP may play for that DAC at a rate it offers DoP at (its carrier, `S32_LE` at the rate over 16 with 24 or more significant bits), by its profile in the bridge's database of DAC models (a rate the profile heard or states DoP at, and does not refuse) or by the user's confirmation of DoP on the DAC's current firmware; `false` with no DAC. Neither says whether DoP's gain check passes or its first use is acknowledged, which `dsdDAC` says. Both describe, and grant nothing: the player plays DSD by its effective policy, whose set `dsdPlayback` publishes. An earlier bridge sent the legacy `output.player.dsdMode` and `allowDoP` here as its boot config held them, whose words were `off`, `native`, `auto` and `dop`; a client holds `dsdMode` as text. No tuple converts DSD to PCM: DoP carries the DSD bits unchanged in a PCM word. A rate the policy converts to PCM, the player converts, never bit-exact: it publishes no tuple, and `dsdPlayback.converted` names it with its plan.

**`codecs`** are the containers the player plays in this release: `flac`, `wav`, `aiff` and `alac` (ALAC in an M4A). A client matches a track by its `codec` in `/v1/manifest`:

| Track `codec` | `codecs` word |
|---|---|
| `FLAC` | `flac` |
| `WAV` | `wav` |
| `AIFF` | `aiff` |
| `ALAC` | `alac` |

Any other `codec` names no container the player plays: `AAC`, which the manifest tells from ALAC in an `.m4a` by its `codec`, `MP3`, `OGG`, and a compressed AIFF-C or WAV. A track with no `codec` cannot be matched, and the player's own refusal decides. `dsf` and `dff` appear only while the player plays a DSD rate, native or DoP (a tuple of `dsdPlayback.tuples`) or converted to PCM (an entry of `dsdPlayback.converted`), mapping `DSF` and `DFF` respectively. A container listed is no promise for every file in it: the player refuses floating-point PCM (`sampleFormat` `"float"`), and a rate, a depth or a transport its DAC does not take.

**`timeSeek`** (additive, optional) says what the player does with a seek within a track, OpenHome's `SeekSecondAbsolute` and `SeekSecondRelative` on its Source, by the kind of content: `pcm` for the PCM containers of `codecs` (`flac`, `wav`, `aiff`, `alac`), and `dsd` for DSD, played native, as DoP or converted to PCM (DoP is DSD carried in PCM words, and DSD the player converts to PCM is DSD too: each is `dsd` whatever its carrier). Each member is a word of the table below. A client reads an absent object, an absent member and a word it does not know as `unknown`: a bridge older than the member sends no object, and a later one may add a member or a word. It says what this bridge's player implements, not whether a seek can be made now: the element sends the same object in every `state`, `unavailable` included. A `supported` kind's seek is still refused with OpenHome's fault 803, `Seek failed`, while the player holds no track to seek in (stopped, releasing to stop or to play another entry, or before anything of the track is known), and at or past the track's end (its exact end included), changing nothing. `dsd` says `supported` only when the player seeks every DSD it plays. From 0.2.5 it seeks DSD it plays native or as DoP, as a `supported` kind's, its target rounded down to a whole byte of the DSD, and not DSD it converts to PCM, so this bridge sends `unsupported`: a client that follows the word sends no seek in DSD, and one sent anyway is answered as the track's transport allows, with fault 803, `Seek failed`, in DSD converted to PCM, changing nothing. A seek in DSD reopens the DAC: one to a few seconds of silence come before its target plays. Whatever the kind, a seek is UPnP's fault 501, `Action Failed`, while no player runs or it is shutting down, while maintenance holds it, and when it was not admitted within its time budget or a Stop, the DAC going away or maintenance overtook it while it waited behind a pause, a resume or a start; one admitted and still waiting when that budget ends answers success, and the reads show whether it then ran. A seek keeps the transport as it was (one while paused stays paused at its target) and continues the track: the queue, `Id`, the track and Time's and Info's `TrackCount` are unchanged, and Time's `Seconds` reads the target at once, then the target plus what has played. A relative target before the track's start is its start. `ProtocolVersion` stays `1`.

| `timeSeek` member | Words |
|---|---|
| `pcm`, `dsd` | `supported`, `unsupported`, `unknown` |

```json
"timeSeek": { "pcm": "supported", "dsd": "unsupported" }
```

This bridge sends exactly that object.

**DSD eligibility comes only from `bridge.dsdPlayback`**, its tuples and its converted entries, never passive DAC capabilities, `dsdDAC`, `dsdMode`, `allowDoP`, MPD facts or PCM rate ceilings. Optional additive objects (protocol v1):

`dsdPlayback` is omitted until the player is ready and its playback backend can
supply policy facts. An available backend with nothing eligible still emits this
object with `tuples: []` and `converted: []`; absence and an empty set grant no
permission. `dsdDAC` is omitted while no DAC is available to that set: no set could
be computed, for want of a fresh reading of the bound DAC, which `dsdPlayback.refused`
then says of every rate (`dsd_dac_unread`). `dsdPlayback` is sent all the same, its
warnings with it, so a DSD state that does not read shows while no DAC does.
`playback` is omitted until that backend has installed an occurrence. No optional
object is emitted as `null`.

The following are the complete member lists (`internal/api/outputs_bridge.go`:
`OutputDSDPlayback`, `OutputDSDTuple`, `OutputDSDConverted`, `OutputDSDRefused`,
`OutputDSDWarning`, `OutputPlayback`, `OutputPlaybackConverted`, and `OutputDSDDAC`
with the objects it holds). “Integer” means a JSON number with no fractional part;
generations, session and occurrence are unsigned 64-bit integers, so clients must
preserve their full precision.

| Object | Always present members (JSON types) | Omitted when empty |
|---|---|---|
| `dsdPlayback` | `bootId`: string; `policyGeneration`: integer; `tuples`: array of tuple objects (never null, `[]` when empty); `converted`: array of converted entry objects (never null, `[]` when empty); `refused`: array of refused rate objects (never null, `[]` when empty); `warnings`: array of warning objects (never null, `[]` when empty) | `publication`: integer; `reason`: string; `model`: string; `bcdDevice`: string |
| Each tuple | `format`: string; `bitRate`: integer; `channels`: integer; `policyId`: string; `pause`: string; `tailMs`: integer; `prefillMs`: integer | `transport`: string; `evidence`: string; `evidenceOn`: string |
| Each converted entry | `bitRate`: integer; `rateHz`: integer; `validBits`: integer; `passbandHz`: integer; `dither`: string; `filter`: string | None |
| Each refused rate | `bitRate`: integer; `reason`: string | None |
| Each warning | `code`: string | `reason`: string |
| `playback` | `bootId`: string; `policyGeneration`: integer; `session`: integer; `occurrence`: integer; `state`: string; `format`: string; `rateHz`: integer; `logicalRate`: integer; `channels`: integer; `validBits`: integer | `policyId`: string; `transport`: string; `packingVersion`: integer; `observedAt`: string; `evidence`: string; `evidenceOn`: string; `converted`: object |
| `playback.converted` | `fromBitRate`: integer; `filter`: string; `passbandHz`: integer; `dither`: string; `gainDB`: number; `clippedSamples`: integer | None |
| `dsdDAC` | `dacKey`: string; `dacToken`: string; `choice`: object; `options`: array of option objects (never null, `[]` when empty); `firstUse`: array of first use objects (never null, `[]` when empty) | `profile`: object |
| `dsdDAC.profile` | `id`: string; `name`: string; `caveats`: array of caveat objects (never null, `[]` when empty) | None |
| Each caveat | `code`: string; `note`: string | `transport`: string |
| `dsdDAC.choice` | `mode`: string; `maxBitRate`: integer; `revision`: integer; `dopConfirmed`: boolean | None |
| Each option | `mode`: string; `offered`: boolean | `rates`: array of option rate objects; `needsConfirmation`: boolean; `blocked`: string; `rateHz`: integer; `validBits`: integer; `passbandHz`: integer; `dither`: string |
| Each option rate | `bitRate`: integer | `evidence`: string; `evidenceOn`: string |
| Each first use | `transport`: string; `state`: string | `bitRates`: array of integers |

No required member is omitted for zero or an empty string. Tuple `tailMs` and
`prefillMs` are signed 64-bit integer milliseconds, including zero. Tuple
`bitRate` is DSD bits/s and `channels` is currently 2. `bootId` is random per
backend boot; `policyGeneration` is monotonic within that boot. `policyId` is an
opaque string, not a token vocabulary.

A tuple's `transport` is `dop` for a DoP policy, DSD carried unchanged in S32_LE
PCM words at the DoP carrier (`bitRate` / 16 Hz, `format` `S32_LE`), and absent for
native DSD: absent never means DoP. `model` and `bcdDevice` are the bound DAC the
set was computed for: its manufacturer and product strings and its USB descriptor
firmware code. An earlier bridge sent an owner-approved record's
`qualificationRevision` and `qualifiedOn` on `dsdPlayback`, and the record's
revision on `playback`; this one reads no record and sends none of them, and a
client reads their absence as it always has. No member carries the DAC's USB port
path or serial number: every occurrence of the bound unit's port or serial, as the
unit reports it and as the boot binding names it, in `model`, a profile's `name` and
a caveat's `note` is replaced with `[redacted]`, and every other string is a word, a
date, a hash or hexadecimal digits.

A tuple's `evidence` is the highest rung of the evidence ladder the bridge has for
it: `listener_confirmed` (a listener's latest answer for that transport and rate,
on the DAC's current firmware, is clean; an owner's approval the bridge migrated
from its legacy DSD keys is one), then, on this box and its current firmware,
`streaming_observed` (an occurrence of the tuple played 5 s of its content without
a fault) and `driver_accepted` (the kernel's driver took that exact format and rate
on this endpoint, under the running kernel; for DoP, its PCM carrier alone), and
`reported` (the bridge's database of DAC models names the transport at that rate
for this model). `evidenceOn` is its date, `YYYY-MM-DD`, absent where nothing dates
it (`reported`, an undated migrated answer, and an acceptance the bridge's probe
holds and has not recorded yet). Both are absent where there is no rung. No rung
says the DAC decodes DSD: `driver_accepted` says what a kernel takes,
`streaming_observed` that a stream ran, and `listener_confirmed` what a listener
heard, on a date.

Each entry of `dsdPlayback.converted` is a DSD rate (`bitRate`, DSD bits/s) the
player converts to PCM for this DAC, with the plan it converts by: `rateHz` and
`validBits` the PCM's (176400, 88200 or 44100 Hz at 24 bits, or 16 for a DAC that
takes no 24-bit target), `passbandHz` its low-pass edge (30000, or 20000 at
44100 Hz), `dither` (`none` at 24 bits, `tpdf` at 16) and `filter`, the
converter's name, which a change of its response changes. A converted rate is
never bit-exact and publishes no tuple; it carries no evidence word, which is a
native or DoP path's. Each entry of `dsdPlayback.refused` is a rate from DSD64 to
DSD256 that plays neither way, with the word it is refused with (the table below),
so the player's tuples, converted entries and refused rates name DSD64, DSD128 and
DSD256 once each. `dsdPlayback.warnings` are what a client must be able to explain:
`migration_record_refused` (an owner's approval record named by the bridge's
legacy DSD keys could not be carried over; `reason` is the legacy reader's word),
`migration_record_missing` (no record to carry over), `migrated_off` (an explicit
`dsdMode: off`, or `dop` with DoP not allowed, became the bridge's default, off,
for every DAC with no choice of its own) and `state_unreadable` (the player's DSD
state did not read: its bytes were kept aside, and every rate is refused until a
choice is written again). The first two are a DAC's, sent while that DAC is the one
bound; the last two the bridge's, sent whatever is bound. `[]` is nothing to
explain.

**`dsdDAC`** is the DAC the player's DSD set was computed for. `dacKey` names its
model, never a unit: `d1-` and 16 lowercase hexadecimal digits, the first 8 bytes
of the SHA-256 of the model's canonical key (its USB vendor and product IDs, the
USB interface its card is and its product string), with the unit's own serial and
port taken out of the product string first, so no key is a function of a serial,
and two units of one model share theirs, and their choice. `dacToken` names the
DAC the set was computed for, as this bridge's player names it until it restarts
(`dsdPlayback.bootId`): `t1-` and 32 lowercase hexadecimal digits, derived under a
key the bridge keeps to itself, so it tells a client nothing of the unit's
strings. It changes with the DAC's model, maker or firmware, and between two
units that share a `dacKey` and whose USB strings differ. A client compares it
only for equality and sends it back with a write of the DAC's choice
(`PUT /v1/outputs/{id}/dsd`, below); a write carrying another token, one from
before the bridge's player restarted included, is refused `dac_changed`.
Older bridges that emit `dsdDAC`, from before the DSD choice route
(`bridgeDSDChoice` absent), send it without `dacToken`, and a client sends no
`PUT /v1/outputs/{id}/dsd` without one.
`profile` is the model's
entry in the bridge's database of DAC models, `id`, `name` and `caveats`, absent
for a DAC the database does not know. A caveat says what the bridge cannot see:
`code` (the table below), `transport` (`native` or `dop`; absent, both) and
`note`, text for a person.

`choice` is the choice that applies: `mode`, as `dsdMode` says it; `maxBitRate`,
the rate above which native and DoP are not played (0 for no cap, else 2822400,
5644800 or 11289600); `revision`, the revision of the DAC's own choice, 0 while it
has none and `mode` is the bridge's default; and `dopConfirmed`, whether the DAC's
DoP confirmation counts on its current firmware.

`options` are four, one each for `native`, `dop`, `convert` and `off`, in that
order, each with its `mode` and `offered`, whether the DAC offers the mode at some
rate. A native or DoP option lists `rates`, each a rate it is offered at with its
evidence, as a tuple's (`[]` for none): native where an altset of the bound PCM
device lists a native DSD format at the rate and the bridge's probe did not refuse
it, DoP where its carrier is offered and the database does not refuse DoP at the
rate. DoP's `needsConfirmation` is `true` where a rate it is offered at needs the
user's confirmation (the database neither heard nor states DoP there, and the DAC's
confirmation does not count), and its `blocked`, present only where the gain check
refuses DoP at every rate it is offered at, is that check's word
(`dop_gain_not_unity`, `dop_gain_unverifiable`). Convert's option carries, while it
is offered, its plan (`rateHz`, `validBits`, `passbandHz`, `dither`, as a converted
entry's); off is always offered. While the player's DSD state does not read, the
set establishes nothing of the DAC, and off alone is offered.

`firstUse` are two, one each for `native` and `dop`: `state` is `pending` (not
acknowledged on the DAC's current firmware), `acknowledged`, or `observed` (an
occurrence of the transport has since played 5 s of its content without a fault);
`bitRates`, ascending, are the rates an acknowledgement covers that a migrated
owner's approval made, absent for every rate. `firstUse` is reported for
information: this bridge plays no rate and refuses no write on it. An earlier
bridge refused a rate whose first use was not acknowledged, as
`first_use_pending`, in `dsdPlayback.refused[].reason` and in
`dsdPlayback.reason`; this bridge gives that word in neither.

On `playback`, `transport` is `dop` for a DoP occurrence, `pcm` for a PCM one,
`converted` for DSD the player converts to PCM, and absent for native DSD.
`packingVersion` is the DSD packer's version (1), absent for PCM and a converted
occurrence. `observedAt` is when the backend last observed the occurrence's sink
(installed, released, reopened or revoked), an RFC 3339 UTC time. A native or DoP
occurrence's `evidence` and `evidenceOn` are its tuple's as the set published now
says them while that set is the one it was admitted under (its `bootId` and
`policyGeneration` the observation's), and otherwise the ones it was admitted with:
a `policyId` does not name the DAC or its firmware, so another DAC's tuple, or the
same DAC's on another firmware, can share it. A PCM and a converted occurrence
carry none. A converted occurrence's `format`, `rateHz` and
`validBits` are its PCM's, its plan's actual values, `logicalRate` is 0, and
`converted` is its plan: `fromBitRate`, the source's DSD bits/s; `filter`,
`passbandHz` and `dither`, as a converted entry's; `gainDB`, 0, unity; and
`clippedSamples`, the samples its conversion has saturated at full scale so far.
That count is live: the player counts as it converts, at least every 4,096 PCM
frames it makes (23 ms of 176.4 kHz audio), ahead of what the DAC has played by
what the player holds, its lookahead of about two seconds and the hardware's
buffer; each request reads it afresh, which costs the player's audio nothing.

`policyGeneration` moves with what plays. A change of the set (a tuple, a
converted plan or a refusal's word, the DAC or its firmware) publishes it at the
next generation; a change that leaves what plays as it was (a transport's first use
observed, an evidence step, the choice's revision, a warning) is published under
the same generation, at the bridge's next reading of its DSD policy, within about
a second (a tenth of one while DSD plays). A client's grant of DSD keys on `bootId`
and `policyGeneration`, which such a change does not move.

`publication` counts this boot's publications of the player's DSD, a new set or a
change of `dsdDAC` alone: within one `bootId` a larger `publication` is later. It
orders two answers, a `GET /v1/outputs` and an answer of `PUT /v1/outputs/{id}/dsd`
among them; it grants nothing. An earlier bridge does not send it.

The current token vocabularies are exact and case-sensitive:

| Field | Tokens |
|---|---|
| `dsdPlayback.tuples[].format` | `DSD_U32_BE`, `DSD_U32_LE`, `DSD_U16_LE`, `S32_LE` |
| `dsdPlayback.tuples[].transport` | `dop` |
| `dsdPlayback.tuples[].pause` | `kernel`, `silence` |
| `dsdPlayback.tuples[].evidence` | `reported`, `driver_accepted`, `streaming_observed`, `listener_confirmed` |
| `dsdPlayback.converted[].dither` | `none`, `tpdf` |
| `dsdPlayback.converted[].filter` | `dsdconv-1` |
| `dsdPlayback.refused[].reason` | `dsd_off_by_choice`, `native_not_offered`, `dop_not_offered`, `dop_gain_not_unity`, `dop_gain_unverifiable`, `dop_confirmation_required`, `dsd_rate_above_choice`, `listener_rejected`, `native_check_required`, `conversion_not_offered`, `dsd_state_unreadable`, `dsd_choice_uncertain`, `dsd_dac_unread` |
| `dsdPlayback.warnings[].code` | `migration_record_refused`, `migration_record_missing`, `migrated_off`, `state_unreadable` |
| `dsdPlayback.warnings[].reason` | `stale_version`, `identity_mismatch`, `hash_mismatch`, `unreadable` |
| `playback.state` | `open`, `released`, `revoked` |
| `playback.transport` | `dop`, `pcm`, `converted` |
| `playback.format` (PCM) | `S16_LE`, `S24_3LE`, `S24_LE`, `S32_LE` |
| `playback.format` (native DSD) | `DSD_U32_BE`, `DSD_U32_LE`, `DSD_U16_LE` |
| `playback.format` (DoP) | `S32_LE` |
| `playback.evidence` | `reported`, `driver_accepted`, `streaming_observed`, `listener_confirmed` |
| `playback.converted.dither` | `none`, `tpdf` |
| `playback.converted.filter` | `dsdconv-1` |
| `dsdMode` | `auto`, `native`, `dop`, `convert`, `off` |
| `dsdDAC.profile.caveats[].code` | `dop_noise_in_hidden_mode`, `mode_switch_caps_rates`, `transition_clicks` |
| `dsdDAC.profile.caveats[].transport` | `native`, `dop` |
| `dsdDAC.choice.mode` | `auto`, `native`, `dop`, `convert`, `off` |
| `dsdDAC.options[].mode` | `native`, `dop`, `convert`, `off` |
| `dsdDAC.options[].rates[].evidence` | `reported`, `driver_accepted`, `streaming_observed`, `listener_confirmed` |
| `dsdDAC.options[].blocked` | `dop_gain_not_unity`, `dop_gain_unverifiable` |
| `dsdDAC.options[].dither` | `none`, `tpdf` |
| `dsdDAC.firstUse[].transport` | `native`, `dop` |
| `dsdDAC.firstUse[].state` | `pending`, `acknowledged`, `observed` |

An earlier bridge's `dsdPlayback.refused[].reason` may also be
`first_use_pending` (`firstUse`, above).

Format sources are `format.DSDU32BE`, `format.DSDU32LE`, `format.DSDU16LE`
(`internal/player/format/dsd_pack.go`) and `format.S16LE`, `format.S243LE`,
`format.S24LE`, `format.S32LE` (`internal/player/format/pack.go`), selected by
`playback.packings` and the effective DSD set (`policy.Effective`,
`internal/player/policy/policy.go`; the engineering harness's approval admission
selects from `playback.effective`). Pause tokens are the policy's constants
`policy.PauseKernel` and `policy.PauseSilence` (`internal/player/policy/policy.go`),
the same words the harness's approval reader takes (`qualification.readApproval`,
`internal/player/qualification/approval.go`); `kernel` uses ALSA PAUSE and `silence`
writes DSD silence. Playback state tokens
are literal constants in `playback.Facts`, `observeOccurrence`, `observeNote`
(`internal/player/playback/live.go`) and `Backend.Revoke` (`native.go`), not
named enum constants. Transport tokens are `playback.TransportDoP` and
`playback.TransportPCM` (`internal/player/playback/edges.go`) and
`playback.TransportConverted` (`live.go`), a converted occurrence's, whose format
is a PCM one; a tuple names `dop` alone, and a native DSD tuple or occurrence names
no transport. The read side's words are the policy's rungs (`policy.Rung*`) and the
words it refuses a rate it decides with, or holds back while a write of the DAC's
choice is not known to be kept (`policy.Reason*`, from `policy.Effective` and
`policy.Intersect`, beside the backend's `playback.ReasonDACUnread` for a set it
could not compute), the converter's dither
words and filter name (`dsdconv.Dither*`, `dsdconv.FilterName`), the DSD state's
modes, transports, warning codes and reasons (`dsdstate.Mode*`,
`dsdstate.Transport*`, `dsdstate.Warning*`, `dsdstate.Reason*`), the database's
caveat codes (`dacprofile.Caveat*`) and the transports its lint lets a caveat
name, the options' modes (`playback.optionModes`), the gain check's words
(`policy.Gain`), and first use's states (`playback.FirstUse*`).
`dsdPlayback.reason` is for display only, not a closed token contract, and it is
distinct from the baseline `bridge.reason` table above. Since the DSD cutover it is
sent only while no rate plays, and it is then the word the effective policy refuses
the lowest rate with (`internal/player/policy/policy.go`,
`internal/player/playback/dsd_policy.go`): `dsd_off_by_choice`, `native_not_offered`,
`dop_not_offered`, `dop_gain_not_unity`, `dop_gain_unverifiable`,
`dop_confirmation_required`, `dsd_rate_above_choice`, `first_use_pending` (an
earlier bridge's word: `firstUse`, above), `listener_rejected`,
`native_check_required` (native DSD on a DAC whose USB vendor and product IDs are a
generic board's, one of the shared reference IDs of the bridge's database of DAC
models, and which that database does not know, at a rate no listener's latest
answer holds clean on the DAC's firmware), `conversion_not_offered`, `dsd_state_unreadable`,
`dsd_choice_uncertain` (a write of the DAC's choice reached the bridge's file and is
not known to be kept, and the state it left plays the rate another way:
`PUT /v1/outputs/{id}/dsd`, `persist_uncertain`),
`rate_not_supported`, `dsd_not_in_this_release` (an earlier bridge's word for a rate the
policy would convert to PCM, which the player now converts), or `dsd_dac_unread` (no set could be
computed: the bridge has no fresh reading of the bound DAC). An engineering harness's
backend sends its approval's words instead. The field has always been free text, so a
client that follows this section shows a word it does not know as text, or nothing,
and decides nothing by it: eligibility comes from `tuples` and `converted` alone,
and `refused` says the word of each rate that plays neither way.
**A client must treat an unknown token as unknown, never as a known one; in
particular it must not infer eligibility from an unknown format or pause.**

The tuple array is the effective exact set, not a Cartesian product, and the
player selects from that same set: at most one tuple a rate, ordered by rate (DSD64,
DSD128, DSD256). Since the DSD cutover the set is the player's effective DSD policy
for the bound DAC, from the DAC's choice in the player's DSD state (or the bridge's
default for a DAC with none), the bridge's database of DAC models, what the kernel
and a silent probe establish of the DAC now, and for DoP a check that every gain
stage on the DAC's playback path is visible and at unity. No first-use
acknowledgement is asked: `auto` plays native wherever the DAC offers it and no
listener rejected it, except on a DAC whose USB IDs are a generic board's (an
interface board's or a chip maker's reference IDs, which the DACs of several makers
ship, so the kernel's DSD offer there is the board's) and which the database does
not know, where native plays only at a rate a listener's latest answer holds clean
and an explicit `native` is refused as `native_check_required`. A rate plays native DSD,
in the first format the DAC offers of `DSD_U32_BE`, `DSD_U32_LE`, `DSD_U16_LE`, or
DoP, or publishes no tuple; a rate the policy converts to PCM, which the player does,
publishes a converted entry and no tuple. A change of the set never moves an occurrence
to another transport: an occurrence plays the transport it was admitted under or
stops (below). The set itself publishes what the policy plays at each rate now: a
rate whose transport a change took away (a gain stage leaving unity takes DoP away)
holds no tuple, or, under `auto` only, the other transport where that one qualifies
by itself, as `auto` tries DoP once native is out at a rate. With no rate playing the player gives the original PCM codecs and ProtocolInfo
bytes. GET only copies the published set, performing no hardware probes.

`playback` is the latest current occurrence's observation. Released/revoked
retain the last observation; capability tuples never substitute for it. Its
generation can precede the current capability generation. Native `logicalRate`
is DSD bits/s; `rateHz` is the actual ALSA word rate. PCM `logicalRate` is always
present and zero; PCM `policyId` is omitted when empty. These observations do
not grant permission for another occurrence.

A change of the set publishes it at the next `policyGeneration` and is reconciled per occurrence: one the new set still plays, on the DAC it was opened on, plays on; one prepared and not yet at the DAC is handed off again and admitted under the new set as any entry is, so it plays if the new set plays its rate and is refused with the new set's word if not; one heard, or whose DSD reached the DAC, is Immediate-stopped, and so is one whose DAC is not the one the new set was computed for (another model, or another firmware). Two are stopped where they would be handed off again: a session's first DSD occurrence once its content has opened and before any of it reaches the DAC, and any occurrence of a session being released. One that has played out, its output drained or closed, is not judged. A session playing PCM with only prepared DSD keeps playing PCM. Recovery never autoplays. A session's first DSD occurrence, every activation, a 100 ms monitor while a session plays DSD and the bridge's own refresh read the policy again, and every device opened for DSD must be the DAC the set was computed for.

| Track evidence, in this bridge's own library | DSD eligibility (also requires a stereo tuple, or a converted entry, of the published set at its rate) |
|---|---|
| DSF, validated fmt with known stereo/rate | Eligible |
| DFF, `raw`, no conflicting DST evidence | Eligible |
| DFF, `missing` or absent evidence | Refuse |
| DFF, `unsupported`, DST or malformed properties | Refuse |
| Missing/invalid/non-stereo channel facts | Refuse |

The bridge independently inspects content at its open and refuses invalid DSF/DFF, or a rate the set does not play, before hardware writes. An edge between occurrences of different transports (native DSD, DoP, PCM) is a drain, a close and a reopen, an honest gap; the owner-approved transition reports of the engineering harness are no part of the player since the DSD cutover. Same-carrier PCM and DoP never join: the device is closed and reopened between them. The outgoing occurrence follows its own release.

**iOS I1–I3 companion PRs remain pending:** stored Track migration, QueueItem propagation, and checking the entire insertion window before DeleteAll/Insert belong to iOS. Bridge Insert cannot inspect a controller's future window. These bridge changes do not claim zero controller mutations or completion of that cross-repository gate; mirror this contract and its fixtures in those PRs.

### `PUT /v1/outputs/{id}/dsd` (additive; `bridgeDSDChoice`)

Gate on the **`bridgeDSDChoice`** feature flag. It sorts between `booklets` and `bridgeOutput`, and it is present exactly while `bridgeOutput` is and this bridge takes the write. The route writes the DSD choice of the DAC the bridge's own player is bound to, the DAC `dsdDAC` describes: its mode, its cap and the user's consents, which `dsdDAC.choice` and `dsdDAC.options` read back. A write is made only while the player is stopped, and the bridge neither stops nor resumes playback for it. While a write runs the player starts nothing: a command that would start playback (a play, Next, Previous, a jump to an entry) is refused, OpenHome's fault 501 `Action Failed` on the player's Source, and leaves the queue and its selection as they were. `ProtocolVersion` stays `1`.

The route is bearer-authenticated and draws from the write rate limit. `{id}` is the `id` of the element of kind `bridge` that `GET /v1/outputs` lists. The body is one JSON object of at most 4 KiB:

```json
{ "dacKey": "d1-…", "dacToken": "t1-…", "baseRevision": 4,
  "mode": "auto", "maxBitRate": 0, "confirmDoP": false, "firstUseAcknowledged": false }
```

`dacKey`, `dacToken`, `baseRevision` and `mode` are required. A client sends the first three from the one `dsdDAC` it holds: its `dacKey`, its `dacToken` and its `choice.revision`, which is 0 for a DAC with no choice of its own. `mode` is `auto`, `native`, `dop`, `convert` or `off`. `maxBitRate` is the rate above which native and DoP are not played: `0` (no cap, and the value when absent), `2822400`, `5644800` or `11289600`. `confirmDoP` is the user's confirmation of DoP on this DAC, and `firstUseAcknowledged` the user's acknowledgement of the first use of the transports the choice plays: each is `false` when absent, so no consent is given by default. The bridge records an acknowledgement and reports it (`dsdDAC.firstUse`), and no write needs one: it plays no rate and clears no rejection. A member this bridge does not know is ignored, so a consent misspelled is a consent not given. A body that is not one such object (malformed, a required member missing or `null`, a member of the wrong type, anything after the object, or more than 4 KiB) is `400` `bad_request`.

The checks run in this order, and the first that fails answers:

| Step | Check | Answer |
|---|---|---|
| 1 | the bearer token | `401` `unauthorized` |
| 2 | the write rate limit | `429` `rate_limited` |
| 3 | the route is served (`bridgeDSDChoice`) | `404` `output_not_found` while `GET /v1/outputs` answers, `404` `local_outputs_not_supported` while it does not; asked without probing MPD |
| 4 | `{id}` is the element of kind `bridge` | `404` `output_not_found` |
| 5 | the body | `400` `bad_request` |
| 6 | its words: `mode`, `maxBitRate` and a `dacToken` of the forms above | `400` `bad_request` |
| 7 | the player runs | `409` `dac_unavailable` |
| 8 | the player is stopped: nothing plays, starts, pauses or releases, no release is unconfirmed, and the admin console's test tone does not hold the DAC (the tone itself changes neither `state` nor `playback` in `GET /v1/outputs`) | `409` `playback_not_stopped` |
| 9 | the bound DAC is read | `409` `dac_unavailable` |
| 10 | it is the DAC the write was made for: `dacKey` and `dacToken` are those of the reading | `409` `dac_changed` |
| 11 | the player's DSD state opened | `409` `state_unreadable` |
| 12 | no earlier write is uncertain (`persist_uncertain`, below) | `500` `persist_uncertain` |
| 13 | `baseRevision` is the revision of the DAC's choice now | `409` `stale` |
| 14 | the DAC offers `mode` at some rate | `409` `mode_not_offered` |
| 15 | a `dop` choice carries `confirmDoP` where a rate DoP is offered at needs a confirmation (`needsConfirmation`) | `409` `dop_confirmation_required` |
| 16 | none in this bridge: an explicit `native` or `dop` needs no `firstUseAcknowledged` (an earlier bridge refused one without it, `409` `first_use_unacknowledged`) | — |
| 17 | the write | `200` once the state is written and kept; `409` `state_unreadable` where the state cannot be written; `500` `persist_failed` where the write did not reach the state's file; `500` `persist_uncertain` where it reached the file and is not known to be kept |

**A listener's rejection** of a transport at a rate (`listener_rejected` in `dsdPlayback.refused`) goes only with that transport's retry: a write whose `mode` is `native` or `dop` where the DAC's own choice was another mode, or it had none, clears that transport's rejections on the DAC's firmware at each rate its `maxBitRate` admits (every rate for `0`). A write that leaves the mode as it was (another cap, a consent) clears none, and neither does `firstUseAcknowledged`.

`500` `persist_failed` answers too where the write was not made: the bridge stopping, or the route's time (about ten seconds) running out while the write waited for an earlier write, a check of the DAC or its reading. Nothing was written. A write that has begun writing the state runs to its end whatever the client does, and its answer is what happened.

**The answer.** `200` is the choice written. Every answer of the write's own, a refusal and a failure among them, carries the player's DSD as the bridge published it when it answered: `dsdPlayback`, `dsdMode` and `allowDoP` together, and `dsdDAC` while that publication names a DAC, each as the element of kind `bridge` carries it in `GET /v1/outputs`. From step 9 on, that is the publication made from the reading of the DAC the answer was decided on, before it answers. A refusal's or a failure's body adds `error` and `message`:

```json
{ "error": "playback_not_stopped", "message": "Stop playback to change DSD",
  "dsdPlayback": { … }, "dsdDAC": { … }, "dsdMode": "auto", "allowDoP": false }
```

The members are absent together where the answer carries no publication: `400`, `401`, `404`, `429`, the `409` `dac_unavailable` of a player that does not run (step 7), `500` `internal`, and an answer whose publication could not be made, whose status is still the write's, a `200` included: the choice was written. `dsdDAC` is absent after `dac_unavailable`, and while the published set names no DAC. No member is ever `null`.

**Ordering.** Within one `bootId`, `dsdPlayback.publication` orders the members of two answers, an answer and a `GET /v1/outputs` included: the larger is the later, and a client shows the latest it has. An answer carries the publication its write made or found, never one made after it, so a `GET` that answers after a `PUT` can carry an earlier publication than the `PUT`'s answer, which the client sets aside. Across two `bootId`s the members say nothing of order: the bridge's player restarted.

**The client's rules.** A client sends `dacKey`, `dacToken` and `baseRevision` from the one `dsdDAC` it holds, never put together from two. It acts on every answer's code: `stale` and `dac_changed` show the DAC's choice as the answer carries it, and the user chooses again; `dac_unavailable` says no DAC can be chosen for now; `dop_confirmation_required` asks the user, and a write carrying the consent may follow (an earlier bridge's `first_use_unacknowledged` the same way, for `firstUseAcknowledged`); `playback_not_stopped` asks the user to stop playback. To retry a transport a listener rejected, the client writes that mode where the DAC's choice is another, with a cap that admits the rates to retry. It reads `GET /v1/outputs` once after each answer, and wherever an answer carries no `dsdPlayback`.

**Applied once.** A write is applied once: the same body sent again answers `stale`, its `baseRevision` no longer the choice's.

**`persist_uncertain`** is a choice that reached the bridge's file and is not known to be kept. Until the bridge's player restarts, a rate plays only where the earlier choice and the new one play it alike, and every other rate is refused as `dsd_choice_uncertain` (`dsdPlayback.refused`); every later write answers `persist_uncertain`, as one does after any other write of the player's DSD state that reached the file and is not known to be kept. At its next start the player reads the file, and what the file holds applies.

### `GET /v1/outputs/{id}/reading` (additive; `outputReading`)

Gate on the **`outputReading`** feature flag. It sorts between `operatorDrivenUpscale` and `pairingEventsSupported`, and it is present exactly when the MPD gate holds: `output.mpd` resolves on and this bridge runs on Linux. The player's gate opens no reading. A bridge that advertises `localOutputs` without `outputReading` (its `localOutputs` its player's alone, or a bridge older than the reading) has no such route. Without the flag the route answers `404` `local_outputs_not_supported`. `ProtocolVersion` stays `1`.

The route is bearer-authenticated. `{id}` is the `id` of a kind `mpd` element of `GET /v1/outputs`; a kind `bridge` element's id is answered `404` `output_not_found`. It returns what that output's DAC receives now, which the bridge reads from the kernel's `/proc/asound` and from the MPD beside it, and the bridge's verdict on the format it receives. It only reads. To MPD it sends `status`, `currentsong`, `replay_gain_status` and `outputs` (and `password`, when one is configured), never a command that changes playback, the queue, the database or MPD's configuration, and it reads `mpd.conf` and the ALSA configuration files without writing either.

```json
{
  "outputId": "…",
  "takenAt": "2026-10-22T12:00:00.123Z",
  "ageMs": 120,
  "state": "whole",
  "stateReasons": [],
  "mpd": {
    "state": "play",
    "songId": 12,
    "elapsed": 4.997,
    "audio": "dsd256:2",
    "replayGainMode": "off",
    "volume": null,
    "xfade": 0,
    "mixrampDb": 0,
    "mixrampDelay": null,
    "outputs": [
      { "id": 0, "name": "alsa", "plugin": "alsa", "enabled": true,
        "attributes": { "allowed_formats": "", "dop": "0" } }
    ],
    "configHint": { "argument": "same" },
    "config": {
      "volumeNormalization": "no",
      "audioOutputFormat": "",
      "output": {
        "name": "alsa", "device": "volumio", "chain": ["empty", "plug", "hw"],
        "mixerType": "hardware", "mixerControl": "", "dop": false,
        "format": "", "allowedFormats": "", "filters": ""
      }
    }
  },
  "song": {
    "uri": "INTERNAL/Demo Library/Album/05.dsf",
    "format": "dsd256:2",
    "row": {
      "path": "Album/05.dsf", "via": "path", "current": true, "codec": "DSF",
      "sampleRate": 11289600, "bitsPerSample": 1, "channels": 2, "isDSD": true
    }
  },
  "dac": {
    "card": 5,
    "id": "Audio",
    "device": 0,
    "subdevice": 0,
    "state": "RUNNING",
    "format": "DSD_U32_BE",
    "rate": 352800,
    "channels": 2,
    "owner": { "tid": 6584, "thread": "output:alsa", "pid": 6551, "process": "mpd" },
    "mixer": { "control": "PCM", "volume": null }
  },
  "verdict": {
    "value": "format_preserved",
    "reasons": [],
    "bitExactness": "not_verifiable",
    "warnings": []
  }
}
```

Every original key is always present; the additive `mpd.configHint` is optional. A list is `[]`, `attributes` is `{}` when MPD sends none, and a value the reading could not establish is `null`.

**The reading.** One reading is taken at a time and served to every call for 500 ms. `takenAt` is when it was taken, on the bridge's clock, and `ageMs` is how old it was when this answer was written. Nothing reads between calls. The bridge reads MPD's `status`, then `currentsong`, `replay_gain_status` and `outputs`, then every card in `/proc/asound`, then `status`, `replay_gain_status` and `outputs` again, so a change across the read shows; then the ALSA configuration and `mpd.conf`. Every step has a deadline, a step that reads files (the `/proc` read, `mpd.conf` with its includes, the command-line hints, the ALSA configuration, the look for the song's row, and the probe that finds MPD) runs under its own, and a reading that cannot be had is still an answer, never an error page. `state` is one of:

- `whole`: every step answered, and the reads before and after the `/proc` read agree.
- `settling`: the reading straddled a change. `stateReasons` holds one or more of `song_changed` (the song id differed between the two reads, `currentsong` named another song, or one of them named no song id while MPD plays), `state_changed` (play, pause or stop differed), `seeked` (elapsed went back, by however little, or moved forward by half a second more or less than the time between the reads), `song_starting` (elapsed under half a second, or none while playing) and `settings_changed` (what MPD reports of its outputs and settings differed between the two sides of the `/proc` read: its `outputs` reply, an output switched on or off or an attribute set with `outputset`, `replay_gain_status`, or `status`'s `audio`, `xfade` or `mixrampdelay`).
- `unknown`: a step could not be had. `stateReasons` holds one or more of `mpd_unreachable` (no session: no endpoint, a refused dial, or a connection that closed or answered outside MPD's protocol), `mpd_timeout` (the dial, a command, or the probe that finds MPD passed its deadline), `mpd_refused` (MPD answered a read with `ACK`, for one a password it requires), `proc_unreadable` (`/proc/asound` could not be read), `proc_timeout` (that read passed its deadline), `alsa_config_unread` (the ALSA configuration, which says which card a PCM name such as Volumio's `volumio` reaches, was not read: its read passed its deadline, one from an earlier reading was still running, it failed, or a file of it, or the `conf.d` directory, that is there could not be read or listed; which card the output names is then not known. A file the bridge read and does not model is not this: it resolves no PCM name, here and for `GET /v1/outputs` alike), `no_card` (this output names no card, or the box has none) and `reading_failed` (the bridge could not take the reading: a step of its own failed; the next reading is taken afresh).

`mpd` is `null` when MPD could not be read, and `song` is `null` then and when MPD is on no song. `dac` is `null` when the output names no card, `/proc/asound` could not be read, or the ALSA configuration was not read. For `reading_failed`, all three are `null`. What was read is reported in every state.

**`mpd`** is MPD's status after the `/proc` read. `state`, `songId` and `elapsed` (seconds) are as MPD sends them. `audio` is MPD's `audio:` line, the format its decoder hands on: `44100:16:2`, `96000:24:2`, `44100:f:2` for floating point, `dsd64:2` for a DSD rate that is a multiple of 44100 (64 × 44,100 one-bit samples a second), and `384000:dsd:2` for one that is not (bytes a second: the one-bit rate is 8 times it). `replayGainMode` is `replay_gain_status`'s mode. `volume` is 0 to 100, `null` when MPD reports no mixer. `xfade` is seconds, `0` when MPD sends none, which it does at 0. `mixrampDb` and `mixrampDelay` are `null` when MPD sends none; MPD sends a delay only above 0. `outputs` is MPD's live `outputs` reply.

`mpd.config` describes the bridge's configured or discovered `mpd.conf`, read again at this reading, and is `null` when that file could not be read. The reading never substitutes a file named by MPD's command line. This configured file supplies the displayed config, the `mpd_conf` warnings, song mapping and the DoP veto when no live `dop` is reported. Its current bytes do not prove which file or settings MPD loaded.

The optional additive sibling `mpd.configHint` is information about the command line of the MPD process holding this card:

| `argument` | Meaning | `path` |
|---|---|---|
| `same` | The validated operand resolves physically to the configured file in the bridge's filesystem view (file identity, including links). | Absent |
| `different` | The validated operand names a different file in that view. Its contents need not be readable and are not read. | Redacted logical operand path |
| `none` | No config operand; MPD's command line calls for its default search. The bridge does not infer which default it loaded. | Absent |
| `no_config` | The command line specifies `--no-config`. | Absent |

**A command line is not proof of the file MPD loaded.** Argv is mutable, mount namespaces can differ even when the roots compare equal, and a process can be replaced before the first identity observation. Paths such as `/proc/self/cwd/...` resolve in the bridge's view. The hint makes no claim about startup bytes or settings in use and never changes `mpd.config`, warnings or the verdict inputs, including for `no_config`.

A hint requires one MPD Tgid on this card, an owner thread matching one enabled live output, argv[0]'s basename `mpd`, and unchanged `/proc/<tgid>/stat` start time around the command-line read. Process roots must compare equal (`SameFile` on proc root links, or matching root-mount device and root fields if links cannot be inspected). Unreadable or ambiguous process evidence omits the hint. Options can occur anywhere, including hidden flags and long `=value` forms; unknown options, `--`, extra filenames, relative paths, backslashes, and empty, `.` or `..` path components omit it. As in MPD, `--no-config` returns before checking file operands. The command line is capped at 64 KiB with an extra byte to detect overflow; raw argv is never emitted or logged. There is no process environment read, HOME/uid fallback or default-search inference. For a file operand, unavailable file identity, a non-file, or an operand that resolves outside the injected config root omits the hint. Identities are compared through root-confined physical resolution. Every operand prefix and symlink target is checked one link at a time. Traversal through `/proc`, `/dev/fd`, `/dev/stdin`, `/dev/stdout` or `/dev/stderr` omits the hint even when the chain ends at an ordinary file: those process-relative names are interpreted in the bridge, not MPD. Resolution failure or a chain exceeding 40 symlink hops also omits it. An unreadable configured file can still have a hint when its identity is available. Every verdict-bearing input, including the configured file, song row and stream-open observation, is gathered before hints run under a separate single-outstanding step, bounded by 500 ms and the time left in the reading. A failed or late hint step omits only hints: it cannot consume song lookup time, suppress a successfully read config or change the verdict. A failed or late config step publishes neither config nor hints. Each card keeps its own hint in the cached reading.

The reading reopens the explicit configured name even when the probe resolves it to a different display path. Relative includes concatenate the unresolved named directory and the include name, then resolve symlinks and `..` physically for opening, root confinement and cycle detection, at every level. A file the bridge read only in part (an include it could not follow, an include pattern, which MPD expands and the bridge does not, a line it could not parse) is shown as far as it was read. `volumeNormalization` and `audioOutputFormat` are as written. `output` is the output whose thread holds this output's card (MPD names an output's thread `output:` and the output's name, cut to 15 bytes) as `mpd.conf` configures it; when no enabled output's thread holds the card (nothing holds it, or another process or thread does), the one `alsa` output MPD reports enabled whose device reaches the card; `null` when there is no such one output: its `name` and `device` as written; `chain`, the plugin type of each stage from the device to this card and PCM device, as the bridge follows it through the `empty`, `plug` and `hw` stages `/etc/alsa/conf.d/*.conf` and `/etc/asound.conf` define (`["hw"]` for `hw:N`, `["plug", "hw"]` for `plughw:N`, `["empty", "plug", "hw"]` for Volumio's `volumio`, an output with no device taking ALSA's `default`), and `[]` when the bridge does not follow the device to a card, or follows it to another card or PCM device; `mixerType`, the mixer MPD gives the output (its `mixer_type`, else `none` when its `mixer_enabled` is false, else the top-level `mixer_type`, else `hardware`, and `""` for a value MPD does not name); `mixerControl` as written; `dop`, the live `dop` attribute, else the file's (the setting, which MPD does not read while the live `allowedFormats` names a format); `format` as written; `allowedFormats`, the live attribute, else the file's; and `filters` as written. The bridge never sends or logs a password from any config file read for the reading (the configured file and its includes), or its own `output.password`. All emitted external strings, including the DAC mixer control, kernel names, song row and hint path, use the combined redaction policy and read `[redacted]` where a secret was.

**`song`** is the song MPD is on. `uri` is as MPD names it: a database path, or a URL with any user name and password left out. `format` is `currentsong`'s `Format:`, MPD's own reading of the file, `""` when it sends none. `row` is this bridge's own row for the file, `null` when the file is not one of its rows. Its `via` is `path` when a library root's path rule (as `GET /v1/outputs` computes it) takes MPD's database path and `os.SameFile` agrees that MPD's file and the root's are one file, or `loopback` when MPD fetches the file from this bridge's loopback track route (`http://127.0.0.1:<port>/dlna/file/<trackID>` on the route's port, `localhost` and `[::1]` included). `path` is the row's path as `/v1/manifest` sends it. `current` is whether the file on disk still has the size and modification time the scanner read. `codec`, `sampleRate` (for DSD, the one-bit rate), `bitsPerSample`, `channels` and `isDSD` are the row's, `null` where it has none.

**`dac`** is the output's card and the playback substream read on it. `card`, `id` (the ALSA id) and `device` (the PCM device) name it. The substream is the one that is open: the only one, else the only one MPD holds. For it, `subdevice` is its number, `state` the kernel's (`RUNNING`, `PREPARED`, `XRUN`, …), `format`, `rate` and `channels` its `hw_params` (`rate` counts frames, so for a DSD format it counts the format's words: DSD256 in `DSD_U32_BE` is `352800`), and `owner` the thread that opened it and its process: `tid` is the substream's `owner_pid` (for MPD, its output thread), `thread` that thread's name, `pid` its process (the thread's `Tgid`) and `process` that process's name, each `null` when `/proc` does not show it. With no substream open these are `null`, and `state` and `format` are `""`. `mixer` is present only when that output's mixer is `hardware`: the DAC's own mixer as MPD drives it, with `control` (`PCM` unless `mixer_control` names another) and `volume` (MPD's 0 to 100, `null` when MPD reports none). It is information only: the DAC still receives the samples, and neither the verdict nor its warnings read it.

**The verdict** is the bridge's, and it claims only what the kernel shows: the format the DAC receives, against the file's own. `format_preserved`: the DAC receives PCM at the file's rate and channels, in a signed integer container of at least the file's bit depth (a wider container carries the file's bits in a wider word: a 16-bit file in `S24_3LE` is `format_preserved`), or native DSD at the file's one-bit rate and channels; nothing resampled the stream on its way. `format_preserved_dop`: it receives a DSD file as PCM frames at the rate and in the format DoP of the file's DSD rate takes, from an output that sends DoP as MPD reports it (**DoP**, below); that is consistent with DoP, and says nothing about whether the DAC locked onto the DoP or decoded it. `withheld`: anything else, with a code in `reasons` for every condition that does not hold, in a fixed order. The verdict says what the DAC receives, never what it plays or does inside, and never that the samples are the file's: **`bitExactness` is `not_verifiable` in every verdict**, `withheld` included. The kernel shows the format a stream reaches the DAC in, not its samples, and what a player the bridge does not run (MPD, on its own or under Volumio or moOde) does to them on the way cannot be verified from outside it: which configuration it runs with, and what its software volume, replay gain or an ALSA stage did. "Bit-exact" is a claim only the bridge's own player can make, since it runs the whole path. The verdict needs a `whole` reading: for a settling or unknown reading it is `withheld` with that state's codes and no warnings. Each reading is judged on its own, so no verdict carries from one reading to the next; what one reading found of each output's stream and of MPD's DoP settings is kept for the next reading, as evidence of an open for **DoP** below and nothing else. A client keeps a verdict only for the `songId` it names and drops it on a song change, a seek, a pause or a stop. A client may weaken the verdict, never strengthen it.

The verdict is `format_preserved` (or `format_preserved_dop`) when all of these hold, and otherwise `withheld` with the code of each that does not:

- **A stream to judge.** MPD plays (`not_playing`). One substream of the card's PCM device is open (`pcm_closed`; `pcm_ambiguous` when several are and not exactly one is MPD's), it is `RUNNING` (`pcm_not_running`), the process that holds it is `mpd` (`owner_not_mpd`; `owner_unknown` when `/proc` does not name the thread or its process), the thread that holds it is the output thread of an enabled output of the MPD the bridge reads (`owner_not_output`), and its `hw_params` give a format, a rate and channels (`hw_params_unknown`). A failure here is the only code given, with no warnings: nothing else is judged for a stream that is not MPD's running stream. The bridge cannot read another user's file descriptors, so it ties the stream to the MPD it dialled by the process name, by the thread's name, which is that of one of the dialled MPD's enabled outputs, and by that MPD playing; a second MPD with an output of the same name holding the card is what this does not rule out.
- **The file.** It is one of this bridge's rows (`source_unknown`), unchanged on disk since the scanner read it (`source_changed`), in a lossless codec: FLAC, ALAC, WAV, AIFF, WavPack, Monkey's Audio, DSF or DFF (`source_lossy` for a lossy codec, which has no sample format of its own to preserve; `source_codec_unknown` for any other). A `"WAVPACK"` row with a `correction` that MPD fetches from the loopback track route is its lossy stream there (`source_lossy`), since the route does not serve the correction file (Client formats); from MPD's own music directory MPD opens the correction file beside it. What MPD's decoder hands on agrees with it: DSD for DSD, the same rate, the same channels where the row has them, and for PCM at least the file's bits, since a decoder may widen a sample (FFmpeg hands 24-bit ALAC on as 32) and never narrows one (`source_mismatch`).
- **MPD's stream.** Its `audio:` line reads (`mpd_audio_unknown`), one enabled output's thread is named as the one that holds the card is (`mpd_output_ambiguous` when two outputs' names are alike in their first 15 bytes), and the stream MPD's decoder hands on is integer PCM or DSD (`stream_float`).
- **PCM.** The card's format is signed linear PCM (`format_mismatch`) at the stream's rate (`rate_mismatch`: the stream was resampled) and channels (`channels_mismatch`), in a container of at least the file's bit depth (`depth_reduced` when it holds fewer bits).
- **Native DSD.** The card's format is DSD at the file's one-bit rate (the frame rate times the format's width: 32 for `DSD_U32_*`, 16 for `DSD_U16_*`, 8 for `DSD_U8`) and channels, and MPD's `audio:` agrees (`rate_mismatch`, `channels_mismatch`, `source_mismatch`; `format_mismatch` for a DSD format of another width).
- **DoP.** The output sends DoP as MPD reports it, read the way MPD's ALSA output decides it: while the output's live `allowed_formats` names a format, the first entry that matches the stream (its DSD rate and channels; `*` matches any) sends DoP when it ends in `=dop` (`dsd64:*=dop`), and `dop` is not read; while it names none, `dop` is on, the live attribute, else `mpd.conf`'s. Otherwise the DSD reaches the card as PCM that is MPD's conversion of it, even PCM of DoP's shape, which the kernel does not tell from DoP (`dsd_converted_to_pcm`: an entry without `=dop`, no entry that matches, an `allowed_formats` the bridge cannot read, or `dop` off). MPD reads these settings when it opens the output, and an `outputset` since changes what it reports, not the stream it opened, so DoP is claimed only for settings the bridge watched the stream open with: the last reading that could tell, at most 10 s earlier, found this PCM device with no stream open or another stream on it (other `hw_params`, another owner), and MPD reported the same `dop` and `allowed_formats` for this output then; or it found this same stream under the same settings, itself watched opening with them, and in the same run: the substream's `trigger_time`, the start the kernel stamps on it, unchanged since a reading that found the run running and at least a quarter second in by its own `hw_ptr` (MPD can reopen the output with the same `hw_params` from the same thread, and only that stamp tells the new run from the old; a coarse kernel clock stamps two starts within one tick alike, and a run that far in started more than a tick before that reading; a seek or an xrun restarts the stream and moves the stamp too, which ends the confirmation until the bridge sees the next open). A reading that cannot tell the stream on the device (its card's substreams not all listed, `/proc` or the ALSA configuration not read) is passed over when it reads every output's `dop` and `allowed_formats` as the last reading that could tell did, and otherwise ends the watch. A reading that finds the stream's run not running, never started, or less than a quarter second in can see the open all the same, but is passed over in the same way for the reading after it. `dop_unconfirmed` otherwise, as for the first reading of a stream already playing; a client that reads the output while playback starts, or across a change of format, sees the open. The card's rate is the one-bit rate over 16 (`rate_mismatch`), its format is signed PCM of at least 24 bits (`dop_container_too_narrow`), and its channels the file's (`channels_mismatch`).

**Warnings.** `warnings` lists each setting the reading read that would change the samples on their way to the DAC, as `{"code": …, "source": …}`, once each, in a fixed order. `source` says where it was read: `mpd` (MPD reported it: `status`, `replay_gain_status`, an `outputs` attribute), `mpd_conf` (the `mpd.conf` the bridge read says it, which MPD may not run with), or `alsa_conf` (the output's ALSA device, as the ALSA files under `/etc` define it or its device string names it, which may not be all that MPD's ALSA loaded). The codes:

- `mpd_replay_gain` (`mpd`): replay gain is on: `replay_gain_status` names a mode other than `off`.
- `mpd_crossfade` (`mpd`): `xfade` is above 0, which mixes the end of one song into the next.
- `mpd_mixramp` (`mpd`): MixRamp is on, a `mixrampdelay` above 0.
- `mpd_software_volume` (`mpd_conf`): the output's mixer, as `mpd.conf` gives it (`mpd.config.output.mixerType`), is MPD's software volume, and MPD reports a `volume` below 100 at either status read (the volume is read on both sides of the `/proc` read, and a change of it does not settle the reading); at 100 MPD's software volume leaves the samples as they are.
- `mpd_normalization` (`mpd_conf`): `volume_normalization` is on.
- `mpd_format_override` (`mpd` for the output's live `allowed_formats`; `mpd_conf` for `audio_output_format`, the output's `format`, or its `allowed_formats` where MPD reports none): MPD converts a stream to the formats it names. What reaches the card is still judged above, and most conversions show there. The live `allowed_formats` is also what says whether the output sends DoP (**DoP**, above), so a DSD stream it turns into PCM is `withheld` with `dsd_converted_to_pcm`, never `format_preserved_dop` with this warning beside it. A conversion that does not show is a DSD file MPD converts to PCM at the rate and depth DoP of it takes by what only `mpd.conf` says, which the kernel does not tell from DoP: beside `format_preserved_dop`, this warning from `mpd_conf` says the frames may not be DoP.
- `mpd_filters` (`mpd_conf`): the output applies filters.
- `alsa_softvol`, `alsa_rate`, `alsa_dmix`, `alsa_route` and `alsa_ladspa` (`alsa_conf`): the output's device, as the ALSA files define it, goes through `empty` and `plug` stages to a `softvol` (software volume), `rate` (a resampler), `dmix` (mixes streams at a format and rate of its own), `route` (routes and mixes channels, as a `plug` with a transfer table, `ttable`, or a `route_policy` does through the route plugin inside it, at the same format, rate and channels) or `ladspa` (a filter) stage, the first such the bridge meets; it does not read past it, so `chain` is `[]` then. alsa-lib's own `dmix` is a `dmix` stage wherever the walk meets it: a `dmix:` device string, the output's device or a slave's, which names its plugin without the files, or the name `dmix` where the files define none (looked up in the files first, so only when they were read whole). alsa-lib's `plug` as a device string (`plug:dmix`, `plug:'dmix:CARD=Audio,DEV=0'`, `plug:SLAVE=…`) is a `plug` stage over its slave argument, which is judged as any slave is.

A warning is information beside the verdict. It never changes the verdict, which claims no sample, and it is given only for MPD's own running stream: not when a condition under **A stream to judge** fails, and not for a settling or unknown reading. Its absence proves nothing: an empty `warnings` says the bridge read no such setting, not that MPD and ALSA apply none. A setting MPD does not report over its protocol (the mixer type, normalization, filters, the ALSA stages) comes from files the bridge cannot show MPD runs with, and nothing from `mpd.conf` is warned of when it was not read or has no block for the output, or when two outputs could be the one holding the card.

**Response** (`404 output_not_found`): `{id}` names no output of this bridge now. When `/proc/asound` cannot be read, the ALSA configuration was not read, the probe that finds MPD passed its deadline without the MPD endpoint the ids are made from, or the reading failed, an id of the right form (64 lower-case hex digits) is answered `200` with `state` `unknown`: what would say which ids exist could not be read. A kind `bridge` element's id is not of that form.

**Response** (`404 local_outputs_not_supported`): the MPD gate is shut on this bridge. Gate on the `outputReading` feature flag.

### DLNA listener: `GET /dlna/artwork/{key}` (additive; `dlnaArtwork`)

The bridge's opt-in DLNA MediaServer (`dlnaServer`) runs on its own LAN-only HTTP listener, beside the bearer-authed `/v1` API.

- That listener has always served track bytes at `/dlna/file/{trackID}` **without authentication**, because a renderer cannot send a bearer token; reach is the gate.
- The listener binds the wildcard (`:7790` by default) but serves only the LAN-eligible interfaces' private and link-local addresses (RFC 1918, a ULA outside Tailscale's range, link-local) and loopback, and announces only an RFC 1918 or link-local IPv4 address of them (its SSDP `LOCATION`, and the `<res>` and cover URLs its ContentDirectory builds), whichever order an interface lists its addresses in.
- A public address beside a private one on a LAN interface is neither announced nor served, and a request whose `Host` names one is answered `421`.
- A connection accepted on any other local address (a public one, the tailnet's, a VPN's, another interface's) is closed before a byte is read.
- SSDP, when destination reporting is armed, answers an M-SEARCH sent to the multicast group or unicast to a served address, refusing a missing or other destination. If destination reporting cannot be armed, the listener warns once and retains the unchecked fallback: it can answer a unicast M-SEARCH to an unserved address, including an unconfigured public address.
- The one exception is the operator's: an IP literal of a public address in `dlna.listenAddress` (never a host name or a wildcard, never a 100.64/10 or Tailscale address) is served and announced, that address alone, and the library is then reachable without authentication from wherever that address routes.
- Bridges before this rule announced and served a LAN interface's public IPv4 address when the interface listed it first.
- A client that builds a renderer URL on a host other than the `LOCATION`'s (the app's fallback to the paired host, where `/v1/health` `endpoints` names no RFC 1918 address) is answered only where that host is one the listener serves.
- Public deployment mode refuses the listener outright (`ShouldEnableDLNA`).
- Cover art was the gap: `/v1/artwork/{key}` lives on the authed listener, so a DLNA renderer or third-party control point browsing the bridge's ContentDirectory had no cover it could fetch, and the CDS emitted no `<upnp:albumArtURI>` at all.

**`GET /dlna/artwork/{key}`** (also `HEAD`; every other method answers `405`) serves **exactly what `GET /v1/artwork/{key}` serves** — the same read path, not a copy: the same three key shapes (release UUID, `local-<sha256>`, 16-hex `artworkVersion` alias), the same `?size=` ladder, the same `Content-Type: image/jpeg` / `Cache-Control` / `ETag` on a hit, and the same `202 pending` / `404 no_image` / `404 not_found` / `400` miss shapes with the same JSON error bodies. The key is **opaque and non-enumerable**: nothing lists covers, a nested path or an empty key is a plain `404`, and a caller can only fetch a cover whose key it already holds. `/dlna/file/`'s posture, applied to covers.

**The key is the app's own cover key.** `{key}` is `artworkVersion ?? artworkMBID` — the `/v1/artwork/{key}` segment, and the value the iOS client persists as an album's `artworkHash`. So a client that already fetches covers from `/v1/artwork/{key}` composes a renderer-reachable cover URL as `<dlna base>` + `/dlna/artwork/` + that same key, where `<dlna base>` is the `http://<host>:<port>` of the bridge's DLNA listener (the SSDP `LOCATION`'s origin — the same base `/dlna/file/{trackID}` uses), and lands on the bytes it already caches.

**The bridge's own CDS uses it.** With the route mounted, every `<item>` whose track has a cover key carries `<upnp:albumArtURI>` composed against the *request's* host (the same per-interface rule the `<res>` file URL follows), and every folder `<container>` whose direct child tracks carry a key advertises the first one in path order (an artist folder whose children are album folders advertises none — there is no single cover to name). A bridge without the route emits **no** `albumArtURI` anywhere: the emission and the mount are gated on the same condition, never on a track merely having a key.

**Feature flag: `dlnaArtwork`** in `/v1/health` `features` (alpha-sorted between `diagnosticsSummary` and `dlnaServer`). Present only when the DLNA listener is up (`dlnaServer`) AND the bridge's artwork read path is wired — the AND-gating `rendererDiscovery` uses. **A client MUST gate emitting a renderer-facing `albumArtURI` on this flag**, never on `dlnaServer` alone and never on the bridge version: a strict renderer that 404s the `albumArtURI` may decline the whole item (the same class as the `duration` attribute lesson), so the URI must never be emitted against a bridge that lacks the route. Pre-flag bridges have no route and advertise no flag; a client that keys on the flag emits nothing to them and loses nothing it had.

Not on a public-mode bridge, ever: the DLNA listener does not start there (`ShouldEnableDLNA`), so neither `/dlna/file/` nor this route exists on the demo bridge or on any public-mode deployment. On a loopback-mode bridge they are reachable from the internet only where the operator makes them so: a public address named in `dlna.listenAddress`, or a port forward or proxy to a LAN address. `ProtocolVersion` stays `1`.

### DLNA listener: `GET /dlna/silence/dsd/{fs}.dsf` (additive; `dsdSilence`)

The same LAN-only, unauthenticated DLNA listener serves a generated stereo DSD silence file. A client that is casting DSD to a renderer which rings when the stream stops (Chord 2go docked to a Hugo 2, MPD 0.21, measured 2026-10-09) switches playback to this file instead of sending a bare stop. The body is a 60-second stereo DSF whose every data byte is `0x69` (the DSD silence byte), including the padding that fills the last 4096-byte block of each channel. It is generated as the response is written: nothing is stored on disk and the full body is not allocated.

**`GET /dlna/silence/dsd/{fs}.dsf`** (also `HEAD`; every other method answers `405`) where `{fs}` is the DSD sampling frequency in Hz, exactly one of `2822400`, `5644800`, `11289600`, `22579200`, `3072000`, `6144000`, `12288000`, `24576000` (64·n × 44,100 and 64·n × 48,000 for n ∈ {1, 2, 4, 8}). Any other segment, including `44100`, `1`, a non-number, a leading zero, or a different extension, is `404`. `Content-Type` is `audio/x-dsf`. `Range` is honoured (`206` with `Content-Range`); `HEAD` returns the same `Content-Length` and an empty body.

The listener answers at most **4** concurrent silence bodies. A `GET` past that cap is `503` and starts no stream. The slot is released when the response finishes or the client disconnects. `HEAD` and a `404` do not take a slot. A client that sends the `GET` and then stops reading blocks the handler once the socket buffer fills, and would hold its slot until the connection died. Each silence `GET` sets a 120-second write deadline when the body starts, enough for a real-time play of the 60-second file plus read-ahead (the app stops the silence after about ten seconds). The response sends `Connection: close`, so that deadline cannot apply to a later request on the same connection. `ReadTimeout` (60 s), `IdleTimeout` (120 s), the 16 KiB header cap and the unset server `WriteTimeout` stay as they are. The stream cap limits how many silence bodies run at once, and the per-response deadline limits how long one of them may block. One DSD512 stereo stream transfers 5.6–6.1 MB/s (fs / 4 bytes per second).

**Feature flag: `dsdSilence`** in `/v1/health` `features` (alpha-sorted between `dsdRender` and `favorites`). Present exactly when `dlnaServer` is: the DLNA listener is up. Absent in public mode, which refuses the listener. A client uses the flag to choose the silence pause and falls back to a plain stop when the flag is absent. `ProtocolVersion` stays `1`.

### `GET /v1/diagnostics` (additive; `diagnosticsSummary`)

Counters and structured state for an operator-facing health view — **no log text**. Atomic-counter and sliding-window reads only: no SQLite queries, no subprocess spawns, so it is safe to poll.

```json
{
  "sqliteLockWaitP50": 0.001, "sqliteLockWaitP99": 0.012,
  "mbCacheHitRatio": 0.87,
  "upscaleJobsInFlight": 2, "upscaleJobsCompletedTotal": 15304,
  "upscaleDurationP50": 4.1, "upscaleDurationP99": 19.7,
  "tailscaleNodeState": "running", "tailscalePeersOnline": 3,
  "logEventCounts": { "ERROR": 2, "WARN": 11, "INFO": 940 },
  "serverUptime": 86400
}
```

Durations are **seconds**; `serverUptime` is seconds since process start, read from the same instant `/v1/health` reports. `tailscaleNodeState` is one of `"starting"`, `"running"`, `"down"` and `"disabled"`; it is `"disabled"` on a bridge not running tsnet — which is why a client should hide the row rather than render a tailnet that was never configured.

The endpoint is **unconditionally wired** on any bridge that has it, so `diagnosticsSummary` is always present in `features`. The flag's only job is therefore to tell a client apart from a bridge **predating the endpoint**, where the route does not exist and the request `404`s — which is why it is still worth checking even though no live bridge omits it.

### `GET /v1/events` (additive, since v1.2)

Server-sent events stream replacing per-resource polling for upscale stats and pairing approvals. Push delivery means iOS can react within tens of milliseconds instead of the 2–5s polling cadence the previous endpoints required, AND iOS doesn't burn radio cycles polling every few seconds while a management section is open.

**Authentication**: standard `Authorization: Bearer <token>` (same rule as every other `/v1/*` endpoint except `/v1/health` and the pairing routes).

**Query params**:
- `topics` (optional): comma-separated allowlist. Example: `?topics=upscale,pairing` subscribes to every event whose topic equals or has the prefix `upscale.` or `pairing.`. Empty / absent = subscribe to all topics. Whitespace around entries is trimmed.

**Response** (`200 OK`, `Content-Type: text/event-stream`):

```text
id: 42
event: upscale.stats
data: {"enabled":true,"pool":{"queueLen":12,"inflight":4,"done":126,"failed":0},"cachedVariants":138}

id: 43
event: upscale.complete
data: {"path":"Music/Diana Krall/Live in Paris/01.flac","variantId":"upscaled-v1-176400-24","sampleRate":176400,"bitsPerSample":24,"completedAt":"2026-05-15T11:40:12Z"}

event: pairing.abc123-def456
data: {"status":"approved","ttlSecondsRemaining":0,"bridgeStartedAt":1735689600123}

event: heartbeat
data: {}

event: dropped
data: {"missed":3}
```

**Topics**:
- `upscale.stats` — fires whenever the bridge's upscale state changes (job queued, completed, failed). Payload matches `/v1/upscale/stats`.
- `upscale.complete` (additive, since v1.3) — fires once per successful variant generation, immediately after the bridge has `UpsertVariant`-committed the row. Payload carries the library-relative source `path`, the resulting `variantId`, the variant's `sampleRate` + `bitsPerSample`, and a `completedAt` UTC timestamp. iOS uses this to reconcile in-flight wand state within ~1 s of the variant landing on disk instead of waiting for the next manifest poll. Failure paths still fire `upscale.stats` (the `failed` counter bumps); `upscale.complete` is success-only by design — `upscale.failed` is a deliberate follow-up.
- `pairing.<requestID>` — fires on `Approve` or `Decline` of the named request. Payload matches `/v1/pairing/<requestID>` for the relevant state **with the secret fields stripped**: `token`, `tokenId`, and `verificationCode` never appear on this shared bearer-authed bus — any paired device can subscribe to `?topics=pairing`, so the minted token is delivered exclusively via the pollSecret-gated `/v1/pairing/{requestId}` poll and its SSE sibling `/v1/pairing/{requestId}/events`. Clients that need the token (the pairing device itself) must use those; bus subscribers only learn that a transition happened.
- `heartbeat` — every 15s; payload `{}`. iOS uses missing heartbeats as a "connection dead" signal that triggers reconnect with backoff. Bridge-internal — iOS parsers swallow this at the transport layer.
- `dropped` — synthetic notice fired when the server's per-subscriber buffer evicted events under back-pressure (slow client, network blip). Payload `{"missed":N}`. iOS treats this as "I missed state — refetch via the polling endpoint to reconcile."
- `favorites.changed` (additive, `protocolVersion` stays `1`) — payload `{"revision":N}`. Published after the transaction that bumped the favorites revision has committed: a revisioned PUT that stored a new document, a legacy whole-document PUT that changed the document, and tombstone collection. A rolled-back write, a stale `409`, and a PUT that left the document unchanged publish nothing. Collection commits on its own, before the compare-and-swap that may still fail, and publishes when it removed at least one tombstone.
- `playlists.changed` (additive, `protocolVersion` stays `1`) — payload `{"epoch":"<backup_epoch>"}`. Published after a commit that changes the playlist list: a PUT that stored a body, a DELETE, a restore of a tombstoned playlist, or a cover-hash change on a live playlist. A smart-mix cover, a cover pruned from a playlist that is already tombstoned, an identical-body PUT that writes nothing, and a `409` publish nothing. The epoch is the current `backup_epoch`. `bridge restore` replaces the epoch in its own process, which has no broker and publishes nothing; a client that reconnects after a restore learns the new epoch from the next playlist GET.
- `library.changed` (additive, `protocolVersion` stays `1`) — payload `{"indexedAt":"<watermark>"}`. `indexedAt` is the later of `MAX(indexed_at)`, `MAX(manifest_deletions.deleted_at)` and the deletion-journal coverage start, in UTC RFC3339 with millisecond precision (`2026-10-07T10:15:04.000Z`), the value `GET /v1/manifest?since=` already parses. A mass delete that resets that coverage publishes the new start, including when it deletes every track. It is not fired during a scan. A scan is exactly the state `/v1/health` reports as `scanState.isScanning`: a scan in progress that is not stalled. A stalled scan does not suppress the trailing debounce. At the end of a successful full scan the bridge publishes one event, after that flag has cleared; every `indexed_at` write made during the scan, enrichment included, is covered by that one event and does not publish its own. When the query finds no watermark, that scan-end event carries the publisher clock. A watermark query error at scan end is logged and that event carries the publisher clock; a note outside a scan still publishes nothing when the query fails. Every other library change shares one trailing debounce of 30 seconds: an `indexed_at` write (enrichment once the scan has finished, a tag write, a rendition, a lyrics or booklet tag, an artwork version, a duplicate-suppression lift) and a journaled deletion or suppression outside a full scan (a trash, a routed reap, a prefix delete, a missing-count clear, a served-to-suppressed stamp). The event goes out once those writes have been quiet that long, carrying the latest watermark. A continuous enrich pass produces one event after it goes quiet. A scan-end event supersedes a debounce that was pending at that moment. A subtree scan does not set `scanState.isScanning`, so its writes take the debounce. A change to the playlist-file index (`playlistFiles`: a playlist file read anew whose entries changed, or a row removed) is a library change too: inside a full scan the scan-end event covers it, and outside one it takes the debounce, with the watermark unchanged when no track moved. A demo bridge publishes none of these three topics.

**Reconnect / replay**:
- Each **publishable** event (`upscale.stats`, `pairing.<id>`, `favorites.changed`, `playlists.changed`, `library.changed`) carries a monotonic `id:` field. Clients persist the last id observed and send `Last-Event-ID: <id>` on reconnect. The synthetic `heartbeat` and `dropped` events deliberately omit `id:` — they're transport-layer signals (keepalive, slow-consumer notice) that the iOS parser handles distinctly from publishable state changes, and including them in the Last-Event-ID stream would let a heartbeat-only window mask a missed publish on reconnect.
- Server holds a 100-event sliding buffer; reconnects within the buffer get the missed events as a replay burst.
- A `Last-Event-ID` the server doesn't recognise (older than the buffer) returns no replay — iOS interprets the empty replay + the next live event as "I missed too much; refetch state."

**Headers**:
- `Cache-Control: no-cache`
- `Connection: keep-alive`
- `Content-Encoding: identity` (defensive against future global gzip middleware that would buffer the stream)
- `X-Accel-Buffering: no` (defensive against fronting reverse-proxies)

**Backwards compatibility**:
- Pre-v1.2 bridges return `404 events_not_supported` from this endpoint. iOS clients fall back to the polling endpoints.
- The polling endpoints (`/v1/upscale/stats`, `/v1/pairing/{id}`) remain authoritative — operators or older clients can ignore SSE entirely.
- This is a fully-additive change. **No `protocolVersion` bump.**

### `GET /v1/upscale/stats` (additive, since v1.2)

Snapshot of the upscale feature's runtime + on-disk state: how many jobs are queued, in flight, finished, or failed, without surfacing the admin console externally. Originally designed for the iOS app's per-share "Upscaling" management section; that iOS surface was removed when upscaling became operator-driven (the `operatorDrivenUpscale` flag), so today the endpoint serves operators and third-party tooling. The wire shape is intentionally identical to the admin tile's `/api/upscale/stats` payload — same numbers in both places.

**Authentication**: standard `Authorization: Bearer <token>` (same rule as every other `/v1/*` endpoint except `/v1/health` and the pairing routes).

**Response** (`200 OK`, JSON):

```json
{
  "enabled": true,
  "soxAvailable": true,
  "pool": {
    "workers": 4,
    "queueCap": 5000,
    "queueLen": 12,
    "inflight": 4,
    "enqueued": 142,
    "done": 126,
    "failed": 0
  },
  "cachedVariants": 138,
  "cachedBytes": 4823917568
}
```


| Field | Meaning |
|---|---|
| `enabled` | Live runtime state, the same gate as `/v1/health.upscaleEnabled`: true while `cfg.Upscale.Enabled` is on AND the bridge has a usable `sox` (on PATH, with FLAC support when the build's format list can be read). The bridge re-checks `sox` at most every 30 s while it runs, so installing it, or PATCHing the feature on or off, moves this field without a restart. The long-lived pool may still be alive while it is false; the contract is "feature is off live". |
| `soxAvailable` | The current `sox(1)`-on-PATH probe result. Omitted when the test harness didn't wire a precheck closure. Operators can install sox without restarting the bridge — within ~30 s the field flips to `true`. |
| `pool` | Live worker-pool snapshot. **Omitted when `enabled` is false**, although the pool itself lives for the whole run. `queueCap` is operator-tunable via `cfg.Upscale.QueueCap` (default 5000). `enqueued`/`done`/`failed` are lifetime counters since the bridge process started — they reset on restart; `cachedVariants` survives. |
| `cachedVariants` | Row count from `track_variants`. Survives across restarts and reflects historical conversion work — non-zero even when `enabled == false` if the operator disabled the feature without `--gc`. |
| `cachedBytes` | The sum of `track_variants.size_bytes`, the size each row recorded when its rendition was written: the sidecar files' total size while every row's file is there. Helps the operator gauge disk usage before deciding to re-enable or `--gc`. |

**Disabled bridge**: `enabled` is `false` and `pool` is omitted. The cache totals count the `track_variants` rows and the sizes they record whatever the gate says (a row whose sidecar has gone is counted until something reaps it), so a bridge that switched the feature off still reports them (the `cachedVariants` row), and one with no rows answers `{"enabled": false, "cachedVariants": 0, "cachedBytes": 0}`, plus `soxAvailable`. iOS treats `enabled: false` identically to a 404 from a pre-v1.2 bridge — render "feature off" without distinguishing a missing endpoint from a disabled feature. An empty cache says nothing about the gate: an enabled bridge with no rows answers `enabled: true` beside zero totals.

**Polling cadence**: there is no iOS poller of this endpoint (the iOS management surface that polled it at 5 s was removed with operator-driven upscaling). The handler is cheap regardless — single SQL `COUNT` + a mutex-protected pool snapshot + a `sox` precheck — so third-party tooling polling at a few-second cadence is fine on Pi-class hosts; the server additionally bounds a wedged query with a 2 s handler timeout.

### `GET /v1/artwork/{mbid}?size=<int>` and `GET /v1/artist-image/{mbid}`

Serve cached album / artist artwork keyed by MusicBrainz release (or artist) MBID. `size` defaults to 500 px for album artwork. The same album covers are also served, unauthenticated on the LAN-only DLNA listener, at `/dlna/artwork/{key}` — see "DLNA listener: `GET /dlna/artwork/{key}`" above; that route is this one's read path under a different mux, keyed identically.

**Artwork keys** (the `{mbid}` segment of `/v1/artwork/`) accept three shapes: a MusicBrainz release UUID, a `local-<sha256>` sentinel (scanner-extracted embedded/folder art), or — since the right-sizing batch — a bare **16-hex artwork content-version tag** (the manifest's `artworkVersion` field). The 16-hex ALIAS exists because clients key their cover caches on `artworkVersion ?? artworkMBID`; the server resolves the tag to the underlying MBID and serves the same bytes. An unresolvable tag answers `404 not_found`. `/v1/artist-image` stays strict-UUID.

**Serving size** is decoupled from the requested `size`: the server stores each cover at ONE tier (scan-written local covers ≤1200 px under their historical `-500` key; enricher covers at the configured `enrich.coverSize`, default 1200) and a request for any supported `size` (250 / 500 / 1200) serves whichever tier exists — requested size first, then a fixed ladder. Clients SHOULD NOT infer pixel dimensions from the `size` parameter; the served JPEG's own dimensions are authoritative. (An earlier revision of this document said covers are "written at 500 px only" and off-size requests could 404 for a cached release; the ladder retires both behaviors.)

**Response** (`200 OK`): JPEG body, `Content-Type: image/jpeg`, `Cache-Control: public, max-age=86400`, and an **`ETag`** (strong, content-stable — every artwork write is an atomic replace, so a changed validator means changed bytes). Clients SHOULD send `If-None-Match` on revalidation; a match answers a bodyless `304 Not Modified`. Both endpoints carry the ETag.

**Response** (`202 Accepted`): the server has seen the MBID in a track AND enrichment for it is still pending — at least one track carrying the MBID has not been processed by the enricher yet (cold cache on first scan, background re-fetch in progress); this case answers `202` while enrichment is on, whatever Deezer's own switch says. On `/v1/artist-image` it is also the answer for an artist whose tracks are enriched while one of them keeps a portrait lookup the bridge will still make (backlog B761): one Deezer's switch refused, or that failed and waits for its retry. That `202` needs both enrichment switches on and a name the lookup is kept by that has not been ended and has failed fewer than five times in a row. Carries `Retry-After: <seconds>` (30 s today); clients SHOULD retry with jittered backoff up to a small cap (iOS uses 5 attempts). Body is the standard JSON error shape with `error: "pending"`.

**Response** (`404 Not Found`, `error: "no_image"`): the MBID is known but enrichment has COMPLETED for every track carrying it and no image was found upstream (Deezer has no portrait for the artist / CAA has no cover for the release). Terminal — clients SHOULD render a placeholder and stop retrying; a later re-scan or forced re-enrichment (`enriched_at = 0`) flips the answer back to 202 if the upstream ever gains an image. On `/v1/artist-image` Deezer's answer that it has no portrait (no match, a `404`, an empty picture) ends the name it was asked by at once, and a failure no wait changes (a picture that is no image, a refused host) ends it at the fifth in a row; the operator's **Retry missing** reopens an ended name. A kept lookup whose name has failed five times in a row in a way a wait may change (Deezer busy or unreachable, an answer cut short, this host's cache) answers `no_image` too, while the bridge goes on retrying it in the background, at most six hours apart, and serves the portrait (`200`) once one arrives: that `no_image` is not terminal, so a client stops its retry ladder there and asks again at a later sync. Added 2026-08-06; before this, the known-but-imageless state answered `202` forever and retry-capped clients paid a full backoff ladder per item per sync.

**Never returned for a `local-<sha256>` artwork MBID.** Those bytes are extracted by the server's library scanner (embedded cover art, or a `cover.jpg` / `folder.jpg` beside the audio file), not fetched from any upstream, so "enrichment complete" carries no information about them — and the scanner restores a missing one on its next pass. A cache miss on a `local-` MBID is therefore always `202`.

**While enrichment is off** (the operator's `enrich.enabled: false`, backlog B617), a miss on a MusicBrainz key answers `404 no_image` where it would answer `202 pending`: the enricher takes no turn while it is off, so a cover or portrait the `202` would promise cannot arrive, and a retry ladder after it buys nothing. **This `no_image` is not terminal**: a client must not cache it for good, and asks again at a later sync, as the iOS app's coverage sweep does for every imageless key at each sync. Everything else answers as above: bytes already cached are served (`200`), a `local-<sha256>` miss is still `202`, an unknown key is still `not_found`, and a fault in the server's pending probe still fails open to `202`. When enrichment is on again, a key whose tracks still wait answers `202` from the next request, and that sweep fills it in with no app change. With only Deezer switched off (`enrich.deezerEnabled: false`), a key whose tracks still wait for the enricher answers `202` as before, and the bridge keeps each artist portrait lookup the switch refused (since backlog B761): a miss on such an artist's key answers this `no_image`, not terminal, while Deezer is off; once it is on, the bridge makes those lookups by itself, the key answering `202 pending` until each name has an answer, has been ended, or has failed five times in a row. An artist enriched before a bridge kept such lookups gets its portrait once the operator presses **Retry missing**, which also reopens the names Deezer's answers or failures ended for the artists it selects.

**Response** (`404 Not Found`, `error: "not_found"`): the image is not cached under the requested key — the MBID (or 16-hex version tag) is unknown: no track in the manifest references it. Since the size ladder, a supported off-tier `size` can no longer produce this for a release whose cover IS cached. Clients SHOULD treat it as terminal *for that key* and render a placeholder rather than re-requesting the same URL.

**Response** (`400 Bad Request`): MBID is not a valid UUID, or `size` parameter is out of range.

Backwards compatibility: the 202 branch is a v1.1 addition; the `no_image` terminal split is additive on top of it. Servers that don't have an MBID probe wired (e.g. tests, legacy) fall back to 404 on any cache miss, matching the v1.0 behavior. No protocol version bump is required — iOS clients that ignore 202 still work (they just see a transient-looking failure), and clients have treated 404 on these endpoints as terminal since v1.0, so the pending→no_image reclassification only stops futile retries. Backlog B761's states add no field, code or header either: an artist-image `202` for a kept lookup is one more case of an answer a client already retries, and its `no_image` that is not terminal is no more final than the one a client already meets while enrichment is off.

### Upscaling (offline PCM variants, additive since v1.2)

The bridge supports an opt-in offline PCM-upscaling feature that pre-renders high-rate FLAC sidecars from CD-rate PCM sources via `sox(1)`. The feature is **disabled by default**; operators enable it via `upscale.enabled: true` in `bridge.yaml` and run `bridge upscale` to populate the sidecar cache. Conversion is always offline — the bridge never modulates bytes in flight, preserving the bit-exact mission.

**DSD → PCM renditions** (additive; `dsdRender`) extend the same machinery to DSD sources (DSF / DSDIFF, including DST-compressed DSDIFF when the bridge's ffmpeg carries the `dst` decoder). They exist for the places DSD cannot play as DSD — CarPlay, wireless outputs, the phone's speaker, a DAC that cannot take the file's DSD rate — where the app would otherwise download the whole DSD file and convert it on the phone. The bridge decodes once (ffmpeg's `dsd_*` decoders, at unity gain) and decimates with sox into two tiers: the **compact** `optimized-dsd-v2-<44100|48000>-16` (the CarPlay / wireless tier; the family rate follows the source — 44.1 kHz for the 2.8224 MHz family, 48 kHz for 3.072 MHz) and the **faithful** `pcm-v2-<176400|192000>-24` (a wired DAC that cannot take DSD256 still gets 24-bit at 176.4 kHz). It is never called "upscaled": the transformation is decimation. Gated on `upscale.dsdRender.enabled` (default OFF) AND an ffmpeg with the DSD decoders on the bridge host; `/v1/health.features` advertises `dsdRender` only while both hold, and it is the same predicate the `pcm` kind reads. A DAC that takes DSD over DoP is never affected — the app keeps sending the original bytes. Both tiers are served through `/v1/download?variant=` bit-exact like every other variant.

#### Wire shape

When the feature is enabled AND the bridge has cached at least one variant for a track, that track's `Track` entry in `/v1/manifest` carries an additional `variants` array:

```json
{
  "path": "Music/Album/01.flac",
  "size": 12345678,
  "mtime": "2026-04-20T12:00:00Z",
  "title": "...",
  "isDSD": false,
  "sampleRate": 44100,
  "bitsPerSample": 16,
  "variants": [
    {
      "id": "upscaled-v2-176400-24",
      "format": "flac",
      "sampleRate": 176400,
      "bitsPerSample": 24,
      "sampleFormat": "integer",
      "sizeBytes": 87654321,
      "label": "Upscaled FLAC 24/176.4"
    }
  ]
}
```

`variants` is `omitempty` — pre-v1.2 bridges, disabled bridges, and tracks with no cached variants emit no field. iOS clients unaware of the field decode cleanly via the lenient default JSONDecoder (no protocol version bump).

Each variant's `sampleFormat` (additive, `omitempty`) is the kind of samples the rendition holds, read from its `format`, as the track's own `sampleFormat` is read from its header: every rendition the bridge writes is FLAC, which is integer-only, so `"integer"`, a DSD source's renditions included; a rendition format the bridge does not know carries none. A client checking a rendition against a renderer reads the rendition's own fields, never the source track's.

A DSD source carries its renditions in the same array, each with the additive **`appliedGainDB`** field:

```json
{
  "path": "Music/SACD/01.dsf",
  "size": 171000000,
  "isDSD": true,
  "sampleRate": 2822400,
  "bitsPerSample": 1,
  "variants": [
    {
      "id": "optimized-dsd-v2-44100-16",
      "format": "flac",
      "sampleRate": 44100,
      "bitsPerSample": 16,
      "sampleFormat": "integer",
      "sizeBytes": 6800000,
      "label": "Optimized FLAC 16/44.1",
      "appliedGainDB": 6
    },
    {
      "id": "pcm-v2-176400-24",
      "format": "flac",
      "sampleRate": 176400,
      "bitsPerSample": 24,
      "sampleFormat": "integer",
      "sizeBytes": 168000000,
      "label": "PCM FLAC 24/176.4",
      "appliedGainDB": 3.2
    }
  ]
}
```

`appliedGainDB` (additive, `omitempty`, present ONLY on DSD-sourced renditions) is the gain baked into the rendition relative to the decoded DSD source, in dB. The nominal value is **+6** — the SACD authoring convention leaves DSD about 6 dB below PCM full scale, and the app's own on-device converter applies the same +6 — but it is **clip-guarded per album** (since the DSD `v2` schema; `v1` renditions were guarded per track): the bridge measures each track's decimated true peak (4× oversampled), and every track of an album gets the boost its hottest track allows, `clamp(0, 6, −truePeak − 1 dBTP)` of the album's highest peak — so a hot master gets less, the field can legitimately be `0`, and an album keeps the balance between its tracks that it was mastered with. A track never gets more than its own guard, and one the bridge cannot place on an album is guarded alone. The album is the one the app groups the track under: its album artist (the artist when untagged), album and year, resolved from the manifest the way the app resolves them. The two tiers are guarded separately, so the compact and faithful renditions of one track can carry different values. A client that wants the source at 0 dB attenuates by exactly this value; a client that wants the +6 plays the file as-is. PCM-sourced variants never carry the field (a nil pointer is omitted; a clamped `0` ships as `0`).

**The value belongs to the rendition id, and a track can list more than one rendition of a family.** When the DSD schema moves (the `v1` → `v2` move is the album-level gain), the bridge renders the new id beside the old one and keeps the old row while its file exists, so a client holding a downloaded copy of the old id still finds that id — and the gain baked into those bytes — in the manifest. A track's `variants` are listed **newest first**, so a client that resolves a family by prefix and takes the first match streams and downloads the current rendition. A client that applies `appliedGainDB` to a downloaded copy must read it from the entry with that copy's own id, never from the first entry of the family.

#### Variant identifier scheme

`id` is opaque to clients but follows a stable convention: `<family>-<schemaVersion>-<targetRate>-<targetBits>`. Four producers exist:

| Family | Minted for | Source | Client resolution |
|---|---|---|---|
| `upscaled-v2-<rate>-<bits>` | `kind: "upscale"` | lossless PCM below the target | the share-level "prefer upscaled" toggle (prefix `upscaled-`) |
| `optimized-v2-<44100\|48000>-16` | `kind: "optimize"` | lossless PCM above the CarPlay floor | CarPlay / cellular / wireless routing (prefix `optimized-`) |
| `optimized-dsd-v2-<44100\|48000>-16` | `kind: "optimize"` under `dsdRender` | DSD | the SAME `optimized-` prefix — every existing `optimized-` routing site admits it unchanged; the hyphenated family is safe because neither repo splits ids on `-` |
| `pcm-v2-<176400\|192000>-24` | `kind: "pcm"` | DSD | prefix `pcm-` — the faithful tier for a wired DAC that cannot take the source's DSD rate |

Clients resolve by prefix only. Future variant kinds get their own prefixes without disturbing legacy resolution.

The schema version bumps only when the on-disk sidecar layout or the sox command shape changes in a way that makes prior sidecars semantically different from a fresh run. The PCM families share `v2`; the DSD families carry their own version, currently `v2` (the album-level gain; `v1` was the per-track guard), versioned INDEPENDENTLY, so a change to the decimation recipe (filter, gain policy, dither) invalidates only the DSD renditions and never the PCM optimizes. Operators don't manage schema versions directly; `bridge upscale --force` re-converts to the current schema. A DSD schema move is driven by the bridge, since a client never requests a family it already holds: the auto-optimize sweep re-renders every DSD compact rendition not on the current schema, and every faithful one a track already holds (it never adds a faithful rendition a track did not have); a bridge without the sweep moves when the operator runs `bridge optimize` and `bridge render`. The superseded rows stay, per the paragraph on `appliedGainDB` above.

#### Feature gate semantics

- `upscale.enabled: false` (default): the bridge makes no new renditions, and withdraws none it has made. That includes work queued before the switch-off: a rendition still queued is dropped when a worker reaches it, and one already rendering finishes. A batch whose files were dropped ends `cancelled`, its counters counting only the files that ran and its `error` saying how many were not rendered; submitting it again renders only those. A kind switched off on its own drops its queued renditions the same way: `kind: "optimize"` with the CarPlay switch (`carPlayOptimize`), and a DSD source's renditions with DSD rendering (`dsdRender`). The manifest emits no `variants` even if `track_variants` rows exist on disk (predictable round-trip — operator can re-enable to expose the cached sidecars without re-conversion). `/v1/health` reports `upscaleEnabled: false` and omits the upscale flags (`carPlayOptimize`, `deleteVariants`, `dsdRender`, `operatorDrivenUpscale`, `upscaleCompleteEvents`), and the routes that change renditions or batches refuse: `POST /v1/upscale` and the two batch mutations with `503 upscale_disabled`, `DELETE /v1/upscale/variants` with `404 variant_not_found`. The reads go on answering as with the feature on: `/v1/download?variant=…` serves a rendition whose row exists (`404 variant_not_found` for a pair with no row, `410` for one gone stale or missing on disk), and `GET /v1/upscale/batches` lists past batches. Switching the flag advances no track's `indexed_at`, so a delta sync does not carry the stripped `variants`, and a client that listed a rendition before the switch-off may still ask for it: a `404` would read as a rendition that is gone, when the operator only stopped new work.
- `upscale.enabled: true` AND a usable `sox` on PATH: full feature operates as documented.
- `upscale.enabled: true` AND no usable `sox` (none on PATH, or a build that lacks FLAC support): the feature is off, as with the flag off, and `/v1/health` advertises `upscaleEnabled: false`. The rest of the server keeps running. The gate is live, never a verdict taken at startup: the bridge re-checks `sox` at most every 30 s while it runs, so installing it turns the feature on within about 30 s, with no restart. A bridge that starts in this state prints one line saying the feature stays off until a usable `sox` is installed.
- `upscale.dsdRender.enabled: true` (default `false`) AND `ffmpeg` on PATH with the `dsd_*` decoders: `/v1/health.features` advertises `dsdRender`; `kind: "optimize"` admits DSD sources and `kind: "pcm"` is accepted; the pre-generation sweep (`autoOptimize`) renders the compact tier of every DSD track alongside the CarPlay ones. Flipping the flag hot-applies (settings PATCH `dsdRenderEnabled`, no restart). Without the decoders the flag is written but nothing renders, `dsdRender` stays absent, and `bridge doctor` names the install line; DST-compressed DSDIFF additionally needs the `dst` decoder (every stock ffmpeg package ships both).

### Waveform (offline audio analysis, additive since v1.8)

An opt-in offline analysis feature that pre-computes a compact **peak-envelope waveform** per track (so the iOS player can render a scrubber waveform without decoding the file on-device) and, since v1.8, a **signal-derived loudness** value. Disabled by default; operators enable it via `analysis.enabled: true` in `bridge.yaml` and run `bridge analyze` on the server to populate the cache. Like upscaling, analysis decodes through `sox(1)` and is always offline — it only **reads** samples to derive metadata and never alters what `/v1/download` serves (the original streams byte-for-byte). DSD sources (`.dsf` / `.dff`) are skipped (sox can't decode 1-bit DSD).

Advertised via the `waveform` flag in `/v1/health.features` (plus `loudness` when loudness measurement is active — see below). Pre-feature bridges omit the flags, omit `Track.waveformTag`, and return `404` from `/v1/waveform` — iOS treats all of these identically (no bridge waveform → it falls through to on-device analysis, rendering the per-track synthetic dust shape until that lands).

#### `Track.waveformTag` (manifest)

When the bridge has a cached waveform for a track, that track's `Track` entry in `/v1/manifest` carries an additional string field, with the feature switched off too (see "Feature gate semantics" below):

```json
{ "path": "Music/Album/01.flac", "size": 12345678, "mtime": "…", "waveformTag": "3b42801f" }
```

`waveformTag` is `omitempty` (absent when no waveform is cached). Its value is a short **content tag** — the first 8 lowercase hex of the sidecar bytes' SHA‑256. iOS uses it as the cache key when fetching `/v1/waveform`: a regenerated waveform (the source file was edited) yields a new tag, so a client caching by tag re-fetches automatically. Writing a waveform bumps the parent track's `indexed_at`, so the new `waveformTag` surfaces on the next `/v1/manifest?since=` delta sync (only when the value actually changed — an identical recompute is a no-op).

#### `GET /v1/waveform?path=<rel>` (bearer-authenticated)

Returns the binary waveform sidecar for the track at `path` (the same library-relative form `/v1/download` accepts; iOS-shaped lowercase/leading-slash paths resolve case-insensitively).

- `200 OK`, `Content-Type: application/octet-stream`, `ETag: "<waveformTag>"`, `Cache-Control: private, no-cache`. The request carries **no content tag** — `path` is its only key — so re-analysis rewrites the body under a stable URL. `no-cache` means "store it, but revalidate", so a client that already holds this sidecar pays one conditional request (`If-None-Match: "<waveformTag>"`) and gets a `304 Not Modified`. Corrected 2026-08-06: this previously advertised `max-age=31536000, immutable`, which instructs a conforming client never to revalidate — pinning a stale waveform and making the `ETag` unusable.
- `400 bad_request` — missing/invalid `path`.
- `404 waveform_not_found` — no waveform cached for this track yet. Switching analysis off does not produce it: a cached waveform is served with the feature off too.
- `410 waveform_stale` — the source file drifted (mtime beyond a 2 s tolerance, or size changed) since the waveform was computed; the client falls through to on-device analysis until re-analysis catches up. `410 waveform_missing_on_disk` — the row exists but the sidecar file is gone (manual wipe / partial GC); same client handling.

##### Sidecar binary format (`1BWF`)

A 22‑byte little-endian header followed by `count` × `[int8 min, int8 max]` peak pairs:

| Offset | Size | Field |
|---|---|---|
| 0 | 4 | magic `"1BWF"` |
| 4 | 1 | format version (`1`) |
| 5 | 1 | flags (`0`) |
| 6 | 4 | `uint32` sample rate (Hz; `48000`) |
| 10 | 4 | `uint32` samples per bucket (`4800` = 0.1 s) |
| 14 | 4 | `uint32` bucket count `N` |
| 18 | 4 | `uint32` duration (ms) |
| 22 | 2·N | `N` pairs of `int8` (min, max), each in `[-127, 127]` |

Buckets are fixed-width in time (0.1 s); map bucket `i` to time `(i / N) × duration`. Peaks are decoded at 48 kHz mono and quantised symmetrically to `int8`. A typical 4-minute track is ~5 KB. The format version in the header bumps if the layout changes; a client that doesn't recognise the version should ignore the sidecar.

#### Signal-derived loudness — `replayGainTrackDB` (additive, since v1.8)

The same offline pass also measures **EBU R128 / ITU‑R BS.1770‑4 integrated loudness** — channel-aware (decoded at the source channel count, not a mono downmix, which would read several dB hot) — and converts it to a **ReplayGain 2.0 track gain** in dB (the gain that brings the program to the −18 LUFS reference). The bridge surfaces it in the **existing** `Track.replayGainTrackDB` manifest field (no new field, no `ProtocolVersion` bump) — populated from analysis **only when the source file carries no ReplayGain tag of its own**, so curated tags always win. A value present in the manifest is therefore either tag-curated or analysis-derived; the two are indistinguishable on the wire by design. The client applies it as playback gain exactly as it always has — never a bit change to the served file.

Advertised via the `loudness` flag in `/v1/health.features`, present alongside `waveform` when analysis is active. Loudness is computed in the same decode as the waveform, so a track gains its `replayGainTrackDB` when it is (re)analyzed; the write bumps the parent track's `indexed_at` so the value surfaces on the next `/v1/manifest?since=` delta (only when it actually changed). It is **skipped — and the field left tag-only —** for silent programs and for sources whose channel layout `sox` can't report. A bridge upgraded to v1.8 re-analyzes its existing waveform cache once to backfill loudness; because the peak envelope is byte-identical to the prior decode, `waveformTag` is unchanged and clients re-fetch no sidecars — only the new scalar syncs.

#### Estimated key + tempo — `keyRoot` / `keyMode` / `bpm` (additive, since v1.8)

The same offline decode also estimates the **musical key** (Krumhansl-Schmuckler correlation over a midrange chroma) and the **tempo** (spectral-flux onset envelope → autocorrelation, with a perceptual prior that suppresses octave errors). Both are **best-effort estimates** — the client should label them "estimated".

Two new `Track` fields carry the key:

```json
{ "path": "Music/Album/01.flac", "size": 12345678, "mtime": "…", "keyRoot": 7, "keyMode": "major", "bpm": 120, "bpmEstimated": true }
```

- `keyRoot` is the tonic as an integer **0–11 with C=0** (0=C, 1=C♯/D♭, … 9=A, 11=B); `keyMode` is `"major"` or `"minor"`. There is no curated key tag today, so these are **analysis-only** — present only when the bridge estimated a key, absent (`omitempty`) otherwise.
- `bpm` is the **existing** tempo field. It stays tag-first: a curated TBPM / BPM / `tmpo` tag always wins; the estimated tempo is spliced in **only when the source has no BPM tag**. A bare `bpm` value is therefore tag-curated *or* estimated, indistinguishable on its own (same contract as `replayGainTrackDB`) — which is what `bpmEstimated` below exists to resolve.
- `bpmEstimated` (additive, since v1.10) is `true` **only** when the served `bpm` is the analyzer's estimate — set at the same tag-absent-only splice, never on a curated tag. It is the client's licence to label the tempo "estimated": **only a positively-marked value may carry the label.** Absence makes no claim — a curated tag, a pre-`bpmEstimated` bridge, and a track with no tempo at all are indistinguishable without it, and a client must render all three with **no** label rather than guess (mislabelling a user's curated tag as an estimate is the failure this field exists to prevent). `omitempty`; `ProtocolVersion` stays `1`.

Advertised via the `keyTempo` flag in `/v1/health.features`, present alongside `waveform`/`loudness` when analysis is active. Key + tempo are computed in the same decode as the waveform + loudness; a track gains them when (re)analyzed, and the write bumps `indexed_at` so they surface on the next delta (only when changed). Both are **skipped** for inputs with too little signal (very short, atonal, or arrhythmic) rather than guessed. A bridge upgraded to v1.8 backfills key/tempo on the same one-time re-analysis as loudness — the waveform bytes and loudness are unchanged, so clients re-fetch no sidecars and only the new scalars sync. `ProtocolVersion` stays `1`.

#### Track quality — `truePeakDB` / `drScore` / `audioMD5State` (additive, since v1.9)

The same offline decode also measures two dynamics scalars, and FLAC sources get an integrity verification pass. Three new `Track` fields, all additive `omitempty` (`ProtocolVersion` stays `1`):

```json
{ "path": "Music/Album/01.flac", "truePeakDB": -0.4, "drScore": 12, "audioMD5State": "verified" }
```

- `truePeakDB` is a **BS.1770-style true peak** in dB relative to full scale: 4× polyphase-oversampled intersample peak detection, measured on the bridge's **48 kHz analysis rendering** (the analysis pipeline's one-decode invariant — a track-level statistic, honestly derived but not a native-rate measurement; the client's own live meter measures the native stream during playback). Values above `0.0` flag a master with intersample overs. Absent for silence.
- `drScore` is the **community DR value** (the Pleasurize Music Foundation / TT DR Offline Meter convention — "DR12"): per-channel 3-second blocks, the dB distance between the second-highest block peak and the energy-averaged RMS of the loudest 20 % of blocks, averaged across channels and rounded. Absent for programs under ~9 s or silence.
- `audioMD5State` is the **FLAC audio-checksum verification** result: `"verified"` when a native-depth decode of the audio hashes exactly to the MD5 the encoder stored in STREAMINFO; `"mismatch"` when a clean, complete decode hashed differently — the audio no longer matches what its encoder checksummed (file modified or corrupt; some tag editors rewrite FLAC without updating the checksum, so a mismatch is a flag, not proof of corruption). Absent when not verifiable: non-FLAC sources, a zeroed (unset) STREAMINFO checksum, uncommon bit depths (12/20-bit), or decode-tool failure — verification **never** reports `mismatch` from a failed or truncated decode.

Advertised via the `trackQuality` flag in `/v1/health.features`, present alongside `waveform`/`loudness`/`keyTempo` when analysis is active. All three ride the same analysis pass and surface via `indexed_at` deltas like the other scalars. A bridge upgraded to v1.9 re-analyzes once to backfill (the `wf4` schema stamp); waveform bytes, loudness, key and tempo are unchanged, so clients re-fetch no sidecars — only the new scalars sync.

#### File provenance — `Track.bandwidthHz` + `GET /v1/spectrum` (additive, v1.10)

A whole-track, time-averaged **frequency spectrum**, measured in the same decode as the waveform. It answers one question: *is this file genuinely hi-res, or a CD upsampled to look like one?*

```json
{ "path": "Music/Album/01.flac", "size": 12345678, "mtime": "…", "bandwidthHz": 22050 }
```

- `bandwidthHz` is the **highest frequency the file actually carries**, in Hz — the top of the highest FFT bin within 60 dB of the loudest bin, averaged across the whole track. `omitempty`.

**An absent `bandwidthHz` means NO ANSWER — never "no content up there".** Beyond the ordinary cases (analysis hasn't reached the track; it was too short to average), there is one routine and important reason for absence: the bridge decodes at **48 kHz**, so it can only see to **24 kHz** — and its decode resampler's passband ends at **~22.8 kHz** (95% of Nyquist), so anything a file carries above that is reshaped by the bridge's own filter before it is measured. When a file's content reaches that region, the bridge reports nothing rather than a number: a measured "stop" inside the filter's transition band is the filter's crossing, not the file's. It must: the whole region reads as 48 kHz's Nyquist — any reported value in 22.8–24 kHz would let a client conclude "consistent with a 48 kHz source" and accuse a genuinely 96 kHz-native master on the strength of the *bridge's own decode filter*. A track can therefore carry a spectrum and no `bandwidthHz`, and that pairing is complete, not partial.

This bounds what the field can be used for, and the bound is deliberate: it is sufficient to identify a **CD-sourced upsample** (which cliffs at 22.05 kHz, comfortably inside the ceiling) and insufficient to distinguish 96 kHz-native from 48 kHz-native. Clients must not present an absent value as evidence of anything.

#### `GET /v1/spectrum?path=<rel>` (bearer-authenticated)

Returns the binary spectrum curve for the track at `path` (the same library-relative form `/v1/download` accepts; iOS-shaped lowercase/leading-slash paths resolve case-insensitively).

- `200 OK`, `Content-Type: application/octet-stream`, `ETag: "<8 hex>"`, `Cache-Control: no-cache`. The ETag is over the curve's own bytes. As with `/v1/waveform`, `path` is the URL's only key, so re-analysis rewrites the body under a stable URL — `no-cache` means "store it, but revalidate", and a client holding the curve pays one conditional request for a `304`.
- `404 spectrum_not_found` — no spectrum for this track yet. Switching analysis off does not produce it: a cached curve is served with the feature off too, as for `/v1/waveform`.
- `410 spectrum_stale` — the source drifted (mtime beyond a 2 s tolerance, or size changed) since the spectrum was computed.

**Body format — `1BSP`, 84 bytes**, little-endian:

| offset | size | field |
|---|---|---|
| 0 | 4 | magic `1BSP` |
| 4 | 1 | format version (`2`) |
| 5 | 1 | reserved (`0`) |
| 6 | 4 | analysis sample rate, Hz (`48000`) |
| 10 | 4 | STFT windows averaged |
| 14 | 4 | band count (`60`) |
| 18 | 4 | `bandwidthHz`, or `0` for absent |
| 22 | 2 | cliff depth in tenths of a dB, `0xFFFF` for absent |
| 24 | 60 | one band per byte: dB **below** full scale, floored at 90 |

The **60 bands are log-spaced from 20 Hz to the analysis Nyquist** by the same construction the iOS live meter uses for its own bars, so the two are drawn on one axis. **A client MUST position the curve using the sample rate in the header, not its own file rate** — the bridge's bands span 20 Hz → 24 kHz regardless of the file's rate, so a 96 kHz file's curve covers only the lower half of a 48 kHz axis.

**Format version 2 is not comparable with version 1.** A v1 blob's cliff was measured against the −90 dB display floor, which capped it at `below − floor`; since real music at 20 kHz sits at −57…−85 dBFS, every v1 cliff reads 10–32 dB and no useful threshold is reachable. v2 measures against −160 dB. A client MUST reject a version it does not know rather than compare across the two.

**Reading the cliff.** It is how far the spectrum falls across the measured ceiling, in dB. Calibrated against real material rather than synthetic signals:

| material | cliff |
|---|---|
| a real resampler wall (CD upsampled to 96 kHz with `sox`) | **99 dB** |
| a genuine hi-res file whose content stops in the 44.1 kHz window | 25–46 dB |
| a genuinely band-limited master (16–20 kHz) | 10–20 dB |

**≥ 60 dB** is the recommended threshold for calling a ceiling a resampler's wall — it sits in the gap between the most extreme genuine file measured and a real upsample. The metric's own bound is `below − (−160)`, so content quieter than about −100 dBFS saturates and reads shallow; that is far below anything a real file carries as content, and the failure direction is a missed detection, never a false one.

Advertised via the `spectrum` flag in `/v1/health.features`, present alongside `waveform` when analysis is active. Pre-feature bridges omit the flag, omit `bandwidthHz`, and return `404` from `/v1/spectrum` — clients treat all three identically. A bridge upgraded to v1.10 re-analyzes its cache once to backfill (the `wf7` schema stamp); waveform bytes, loudness, key, tempo and the quality scalars are all unchanged, so clients re-fetch no waveform sidecars — only the spectrum and `bandwidthHz` are new. `ProtocolVersion` stays `1`.

#### `GET /v1/analysis/stats` (bearer-authenticated)

Authenticated read-only snapshot of the analysis feature, mirroring the admin tile. Cheap (one SQL `COUNT` + a TTL-cached sox precheck).

```json
{ "enabled": true, "soxAvailable": true, "cachedWaveforms": 24518, "cachedBytes": 124857600 }
```

`enabled` reflects live runtime state (config flag AND sox available); `soxAvailable` is omitted when no precheck is wired. There is no live `pool` field — the snapshot surfaces cached totals only. Generation runs via the `bridge analyze` CLI and an automatic serve-side background sweep that picks up newly-scanned tracks on a settle-delay-then-scan-interval cadence. Pre-feature bridges return `404` (the route is unregistered); iOS treats that identically to `{enabled: false}`.

#### Feature gate semantics

- `analysis.enabled: false` (default): the bridge analyses nothing new, and withdraws nothing it has measured. That includes work queued before the switch-off: a track still queued is dropped when a worker reaches it (the background sweep offers it again on its first pass with analysis on), and one already being analysed finishes. `/v1/health.features` omits the analysis flags (`waveform`, `loudness`, `keyTempo`, `trackQuality`, `spectrum`), so a client that gates on them asks for no curve. The manifest goes on carrying what was measured while the feature was on (`waveformTag`, an analysis-derived `replayGainTrackDB`, `keyRoot`/`keyMode`, an estimated `bpm` with `bpmEstimated`, `truePeakDB`, `drScore`, `audioMD5State`, `bandwidthHz`), and `/v1/waveform` and `/v1/spectrum` go on serving the cached curves, with the answers they give with the feature on (`404` for a track with none, `410` when the source changed since). A bridge that never ran analysis has none of them to send. Switching the flag advances no track's `indexed_at`, and a client holding a curve, or a manifest row naming one, keeps a working answer: the operator stopped new work, not the use of what exists.
- `analysis.enabled: true` AND a usable `sox` on PATH: full feature operates as documented (`waveform` + `loudness` + `keyTempo` + `trackQuality` + `spectrum`).
- `analysis.enabled: true` AND no usable `sox` (none on PATH, or a build that lacks FLAC support): the feature is off, as with the flag off, and `/v1/health.features` omits the analysis flags. The rest of the server keeps running. As for upscaling, the gate is live, never a verdict taken at startup: `sox` is re-checked at most every 30 s while the bridge runs, so installing it turns the feature on with no restart.

### Lyrics (additive — Mirror-PR B1, v2.0)

**`GET /v1/lyrics?path=<rel>`** serves ONE normalized lyrics document per
track — the scanner's precedence pick across every source the file carries:
a sidecar `<stem>.ttml` (word timing, agents, background vocals,
translations) > a sidecar `<stem>.lrc` (the user's explicit override) > ID3
`SYLT` (rendered to LRC; a run of syllable entries becomes ONE line carrying
enhanced `<mm:ss.xxx>` word tags) > Vorbis `SYNCEDLYRICS` > LRC-shaped
`USLT` / `©lyr` / `LYRICS` text > **synced `atlas-lrc`** > plain `USLT` /
`©lyr` / `LYRICS` / `UNSYNCEDLYRICS` > `<stem>.txt` > **plain `atlas`** — the
same order the app's own sidecar pick uses for the local tiers.

The two `atlas` entries are the optional NETWORK tier (bridge-side
`atlas.lyricsEnabled`, default off): for a track carrying no lyrics of its own,
the bridge resolves a recording through a self-hosted Atlas and stores what it
relays from LRCLIB. They STRADDLE the local sources rather than sitting below
them, which is the app's own "timing outranks source" rule expressed in one
ladder: a synced network document beats every UNTIMED local one, including the
operator's own `.txt`, because a synced lyric is a different product from an
unsynced one — and loses to every TIMED local one, because between two timed
documents the operator's file is the better authority. Plain `atlas` is last
outright; any local document is at least as trustworthy. A bridge with the tier
off never produces either, and the wire shape is identical whichever tier won —
`source` is not a wire field. Sidecars match by case-folded
stem; only UTF-8 (with or without a BOM) and BOM-marked UTF-16 sidecars are
read — a legacy-encoded (GB18030 / Shift_JIS) sidecar is left to the
client's own sidecar tier, which reads the file directly and runs its
encoding ladder.

Manifest: `Track.lyricsTag` (`omitempty`) — the first 8 hex of the SHA-256
over the CANONICAL document: `format`, `synced`, `language` and the
NORMALIZED body (BOM stripped, CRLF→LF, NFC, trailing whitespace trimmed per
line), so every client-visible field re-keys it. Column-derived at read time
like `waveformTag`; absent = no lyrics. A row whose tag changed (appeared,
changed, vanished) bumps its `indexed_at`, so a delta sync carries exactly
the tracks whose lyrics moved; an edited sidecar under an unchanged audio
file re-extracts on the next scan (the skip gate compares the sidecar's live
stat), and a tag-identical re-extraction bumps nothing. A sidecar that
yields no document (empty, oversized, legacy-encoded) is remembered by its
stat only — no tag, no endpoint — so it never re-extracts the audio file
until it changes.

Response `200`, `Content-Type: application/json`:

```json
{"format": "lrc", "synced": true, "body": "[00:01.000]First line\n[00:04.500]Second", "language": "en"}
```

`format` is `lrc` | `text` | `ttml`; `language` (BCP-47) is omitted when
unknown. Headers: `ETag: "<lyricsTag>"` + `Cache-Control: private,
no-cache`; a matching `If-None-Match` answers `304`. `404 lyrics_not_found`
when the bridge has no lyrics feature or the track has none; `410
lyrics_stale` when the LYRICS SOURCE drifted since extraction — the
sidecar's mtime/size when the row came from one, else the audio file's,
under the same 2 s mtime tolerance as `/v1/waveform`. A document from the
NETWORK tier is exempt from that check and never answers `410`: it has no local
provenance, so its stat fields are zero and comparing them against the audio
file's would answer stale to every request, forever — and binding it to the
audio file instead would only move the bug, since a tagger writing a genre
changes the mtime of a file the lyrics never came from. Freshness for those rows is the
bridge's own business. Bodies are ≤ 512 KiB.

Feature flag: `lyrics` in `/v1/health` `features` (between `loudness` and
`operatorDrivenUpscale`). `ProtocolVersion` stays 1 — a pre-lyrics client
ignores `lyricsTag` and never calls the endpoint; a pre-lyrics bridge
advertises no flag and the client's other tiers stand in. The network tier
carries NO flag of its own and needs none: it changes which document a bridge
has, never the shape of what it serves, so a client cannot tell and does not
have to.

### Atlas rich-tier metadata (additive — Phase 2)

Optional artist-bio / album-description / genre enrichment from a self-hosted **Atlas** service (`github.com/acoseac/1-bit-atlas`), enabled via `atlas.enabled: true` in `bridge.yaml`. Disabled by default. **The open-source bridge never holds an Atlas credential.** The closed-source 1-bit app holds the Atlas `read:bridge` key, fetches per-entity rich metadata from Atlas, and **ferries it into the bridge**, which caches it (in standalone `release_atlas` / `artist_atlas` SQLite tables, MBID-keyed, never spliced into the manifest) and serves it back to all the user's devices. `ProtocolVersion` stays `1`.

Advertised via the `atlasEnrichment` flag in `/v1/health.features`. Pre-feature bridges omit the flag and return `404` from the routes below.

#### `POST /v1/atlas-ingest` (bearer-authenticated)

The app pushes per-entity metadata. Body carries an optional `release` and/or `artist` object (at least one required):

```json
{
  "release": { "mbid": "<uuid>", "found": true, "description": "…", "recordLabel": "…", "genres": ["…"], "descriptionSource": "bandcamp", "descriptionSourceUrl": "https://…", "atlasEtag": "…" },
  "artist":  { "mbid": "<uuid>", "found": true, "bio": "…", "bioSummary": "…", "genres": ["…"], "bioSource": "wiki", "bioSourceUrl": "https://…", "atlasEtag": "…" }
}
```

`found: false` with empty fields writes a **tombstone** (Atlas was checked and had nothing) so the entity isn't re-queried on every view. The optional **`descriptionSource`/`descriptionSourceUrl`** (release) and **`bioSource`/`bioSourceUrl`** (artist) attribute the winning text to its origin (`wiki` / `bandcamp` / `lastfm` / `tadb` / `qobuz`) so the client can render "Read more on \<source\>" for CC-BY-SA / ToS compliance — additive, older clients omit them. Validation: `mbid` must be a UUID; `description`/`bio`/`bioSummary` ≤ 16 KiB, `recordLabel` ≤ 1 KiB, source name ≤ 64 B, source URL ≤ 2 KiB, ≤ 32 genres of ≤ 256 B each; whole body ≤ 256 KiB. **`ingested_at` is stamped bridge-side** (never taken from the body — the bridge owns its cache-freshness clock). Returns `200 {releaseIngested, artistIngested}`.

#### `GET /v1/atlas-meta/{release|artist}/{mbid}` (bearer-authenticated)

Serves the cached metadata. This is the iOS **Read-Before-Write gate**: the app asks the bridge first and only fetches from Atlas on a miss/stale entity.

```json
{ "found": true, "ingestedAt": "<RFC3339>", "ttlSeconds": 2592000, "description": "…", "recordLabel": "…", "genres": ["…"], "source": "bandcamp", "sourceUrl": "https://…" }
```

(artist responses carry `bio`/`bioSummary` instead of `description`/`recordLabel`.) **`source`/`sourceUrl`** attribute the primary text (the description for a release, the bio for an artist) to its origin — present only when a source contributed; both omitted on a tombstone. `ttlSeconds` is the operator's freshness window (`atlas.metaTtlHours`, default 720 h) — the client treats the row as stale once `now − ingestedAt > ttlSeconds` and re-fetches. **`404`** means the entity was **never checked** (the client then queries Atlas); a **tombstone** returns `200` with `found: false` (checked, nothing — don't re-query until the TTL elapses).

#### `POST /v1/atlas-harvest/credential` (bearer-authenticated — additive, Phase H)

Provisions the bridge-driven **bulk harvest**. The iOS app (which alone holds an App-Attest identity) mints a device-bound `bulk_harvest` token at Atlas and hands it to the bridge here; the bridge persists it locally (0600, never in the manifest DB) and its background harvest client submits the library's artist MBIDs to Atlas, delta-syncs the harvested Tier-1 bios, and caches them in the same `artist_atlas` overlay `GET /v1/atlas-meta/artist/{mbid}` serves. The open-source bridge thus never carries a long-lived Atlas secret of its own — the credential is the user's attested device's, revocable at Atlas.

```json
{ "token": "<atlas bulk_harvest bearer>", "atlasBaseUrl": "https://atlas.example", "expiresInSeconds": 2592000 }
```

`token` is required; `atlasBaseUrl` MUST be an `https` URL (the bridge dials it with the bearer — http is rejected to avoid cleartext token transport); `expiresInSeconds` ≤ 0 (or omitted) means "unknown expiry". **`200`** `{ "ok": true }` on success. Advertised by the bridge accepting the route; gated on `atlas.harvestEnabled` (a bridge with the feature off returns `404 harvest_not_supported`). The harvest client is dormant (cheap idle ticks) until a credential is provisioned.

#### `DELETE /v1/atlas-harvest/credential` (bearer-authenticated — additive)

Revokes the bulk harvest: the bridge forgets the credential it holds at once, so its harvest client stops using it at its next tick and the token leaves the bridge's state file. Clients call it when the user switches the library harvest off; before this route, switching off only stopped the app's renewals, and the credential the bridge already held stayed usable until it expired. The harvest's sync position is kept, so a later `POST` for the same Atlas resumes where it stopped.

No body. **`204`** with or without a credential held, so a client can call it on every switch-off without asking first. That includes a bridge with `atlas.harvestEnabled` off: its state file can still hold the credential from when the harvest was on, and re-enabling the harvest reads that file again, so the bridge clears it there too. **`204` is the only answer that means revoked.** **`403 demo_read_only`** on a `demoMode` bridge, whatever its harvest setting, whose one harvest credential is shared by every demo user and is not revoked by one of them; clients skip the call there. A bridge that predates the route answers `405`: it **cannot revoke**, and a credential it holds stays usable until it expires, so a client must not report the credential as cleared. The same holds for any other answer, and when the call does not reach the bridge. `ProtocolVersion` stays `1`.

### PDF album booklets (additive, since v1.8)

Digital booklets for releases, sourced through the operator's Atlas mirror and cached on the bridge. **No provenance is exposed anywhere on this surface — by design.** The wire never names where a booklet came from; clients present booklets as library content.

Advertised via the `booklets` flag in `/v1/health.features` — present only on bridges with the Atlas harvest credential wiring (`atlas.enabled` + `atlas.harvestEnabled`). Pre-feature bridges omit the flag and return `404` from the route below.

#### `Track.bookletTag` (manifest — additive field)

A non-empty `bookletTag` on a manifest track advertises that `GET /v1/booklet/{musicBrainzAlbumID}` serves a PDF booklet for that track's release. The value is an **opaque content tag** for cache-busting: it changes when the booklet's bytes change upstream, and the row's `indexed_at` bumps on any change, so delta-sync (`/v1/manifest?since=`) re-delivers the affected tracks. Keyed by **`musicBrainzAlbumID`** (not `artworkMBID` — a locally-curated cover doesn't preclude a booklet). Omitted (`omitempty`) when no booklet exists; pre-feature clients ignore the field. `ProtocolVersion` stays at `1`.

#### `GET /v1/booklet/{mbid}` (bearer-authenticated)

Serves the cached PDF for the release MBID (strict UUID validation).

- **`200`** — `application/pdf`, served with Range support (`http.ServeContent`), `Content-Disposition: inline`, `Cache-Control: private`.
- **`202` + `Retry-After: 30`** — the booklet is known + available but the bridge's background download hasn't landed it yet. The request also *prioritizes* that release in the download queue, so a client retrying after the window typically succeeds on the first retry. Same pending semantics as `/v1/artwork`.
- **`404`** — unknown release, or no booklet exists for it (also the shape pre-feature bridges return).

Booklets can be 10–64 MB; clients should download once and cache keyed by `(mbid, bookletTag)`.

### Playlist backup (additive, since v1.6; user-wide since v1.7)

Playlist backup. The bridge is a **safe, not a player**: a playlist may mix tracks from several bridges plus local/SMB sources. Items owned by this bridge are stored as resolvable `path`s; items owned by another bridge (or device-local / SMB) are stored as **opaque references** the bridge never resolves or serves — iOS re-resolves them locally on restore against its own shares.

All four routes require the `X-Device-Token` header (the durable recovery token). Advertised via the `playlistBackup` flag in `/v1/health.features`; pre-feature bridges return `404` from these routes.

**Scoping.** Backups are **user-wide**: every paired device belongs to the bridge operator, so any device can list, restore, update, or delete any playlist — recovery is initiable from any of the user's devices, not just the one that backed the playlist up. Bridges with this behaviour additionally advertise the `playlistsCrossDevice` flag in `/v1/health.features` and never emit the `playlist_conflict` 409 described below; pre-flag (v1.6) bridges scope each route to the calling `X-Device-Token` instead (one device never sees another's backups) and may emit it. The device token on a write records **last-writer provenance** (shown in the bridge admin console); a future multi-user mode would re-scope visibility by user.

**`PUT /v1/playlists/{id}`** — upsert. `{id}` is the client's stable lowercase UUID. Body:

```json
{
  "id": "5d9a2f4c-8e21-4c3a-9b77-0f1e2d3c4b5a",
  "name": "High-Res Favorites",
  "lastModifiedAt": 1730000000000000000,
  "items": [
    { "position": 0, "path": "Pink Floyd/Dark Side/Money.flac" },
    { "position": 1, "originFingerprint": "AB:CD:…:FF", "originPath": "Diana Krall/Live/01 Romance.flac", "title": "Isn't It Romantic", "artist": "Diana Krall" },
    { "position": 2, "originFingerprint": "local", "originPath": "<opaque iOS reference>", "title": "…", "artist": "…" }
  ]
}
```

`lastModifiedAt` is the client's wall-clock **UnixNano (UTC) integer** — the LWW guard key (never a float/string round-trip). Each item sets **either** `path` (local, resolvable) **or** `originFingerprint`+`originPath` (foreign/opaque) — never both, never neither (`400 bad_request` otherwise). `originFingerprint` is the owning bridge's colon-hex cert fingerprint, or one of the sentinels `"local"`, `"smb"`, `"upnp"` and `"mpd"`. **`"mpd"` (iOS B317, 2026-10-14) names a track in an MPD player's own library on the client**: the iOS app resolves it only against its `.mpd` sources, by (source, path), never against an on-device or SMB source with the same relative path. iOS builds of B317 before round 4 sent such a track as `"local"`. **Foreign sentinels are opaque to the bridge**: it validates only the local-XOR-foreign shape and stores and returns `originFingerprint` as sent, so a new sentinel is additive and needs no protocol bump. A client that does not know a sentinel resolves nothing for it and carries the item forward unresolved; an iOS build before B317 reads `"mpd"` as an unknown bridge fingerprint, finds none, and does exactly that. **Every sentinel names a source KIND, not which source** (iOS B392, 2026-10-14): with two client sources of one kind (two on-device folders, two SMB shares, two UPnP servers, two MPD players) whose libraries hold the same relative path, a reference resolves to whichever source of that kind the client meets first, possibly the wrong one. Richer forms (`"upnp:"` plus the server's UDN, a player identity for `mpd`) are a follow-up that needs its own wire note; nothing sends them today, and the bridge, which stores the fingerprint opaquely, would need no change to carry them. The Favorites section below uses the same set. (The `upnp` sentinel was missing from this line until 2026-09-05 — `PlaylistSerialization.foreignFingerprint` has emitted it for `.upnp` shares since UPnP sources shipped, and the Favorites section below already listed all three, so a validator written to the two-sentinel form rejects playlist items iOS already sends.) `position` is the authoritative 0-based order. Body capped at 16 MiB.

The body may also carry optional `baseLastModifiedAt` (UnixNano), the stored stamp this device last applied for this playlist on this bridge. Bridges advertising `playlistListRevision` in `/v1/health.features` honour it. An old client omits the field and stays on the stamp guard below.

- **`200`** `{ "id": "…", "stored": true, "lastModifiedAt": <stamp> }` — accepted. `lastModifiedAt` is the stamp stored, or the stamp left in place when nothing was written. An old client ignores the field.
  - **No `baseLastModifiedAt`.** The stamp guard, including when the name and items already match: inbound `lastModifiedAt` ≥ stored, or a new id. An identical body with a strictly older stamp is `409` `stale`. An identical body with a newer stamp stores that stamp. A new id ignores a base that happens to be present.
  - **`baseLastModifiedAt` equals the stored stamp, body differs.** Accepted whatever the client stamp is. The stored stamp is the client's if it is strictly greater, otherwise the stored stamp plus one nanosecond.
  - **`baseLastModifiedAt` equals the stored stamp, and the body apart from the stamp already equals the stored playlist** (name and items). Nothing is written. The `200` returns the stored stamp. The identical-body check comes before the base is compared, so an identical body whose `baseLastModifiedAt` is not the stored stamp is also `200` and writes nothing, live or deleted. A live playlist that omits the base is not this check.
- **`409`** `base_mismatch` — `baseLastModifiedAt` is present and is not the stored stamp, and the body differs from the stored playlist. Nothing is written. An identical body is not this code. The body carries the full stored playlist in `server`, including a tombstoned row. `server.deleted` is `true` when that row is tombstoned and is omitted on a live row. Of a deleted playlist whose content the bridge has erased (below), `server` carries `"deleted": true`, an empty `name` and no items (`"items": []`). This code is only this case. It is not `stale`.
- **`409`** `stale` — no `baseLastModifiedAt`, and the inbound stamp is strictly older than the stored one, including when the name and items of a live playlist already match. The body carries the full server playlist when the re-read succeeds:
  ```json
  { "error": "stale", "message": "server copy is newer", "server": { "id": "…", "name": "…", "lastModifiedAt": 1730000000000000001, "items": [ … ] } }
  ```
- **`409`** `playlist_conflict` — *(v1.6 device-scoped bridges only; never emitted by bridges advertising `playlistsCrossDevice`)* the id exists under a different device (practically impossible with UUIDs; guards against a guessed-id overwrite).

**`GET /v1/playlists`** — summaries across all of the user's devices (caller-scoped on pre-`playlistsCrossDevice` bridges):

```json
{ "epoch": "7f3c1a9e4b20d8aa11c0e6f54d2b7091", "playlists": [ { "id": "5d9a…", "name": "High-Res Favorites", "trackCount": 42, "lastModifiedAt": 1730000000000000000 } ], "deletedIds": ["7c1b…"] }
```

`epoch` is the backup epoch (32 hex characters), the same value `GET /v1/favorites` returns. The response carries a strong `ETag`, `"<epoch>.<sha256>"`, where the hash is SHA-256 of the canonical JSON of the summaries (including `imageHash`, empty when none) and `deletedIds`, keys in a fixed alphabetical order. `If-None-Match` follows RFC 9110 the same way favorites do: comma-separated validators, weak comparison, `*` matches whenever the epoch exists (an empty list included), and a match is `304` with an empty body and the same `ETag`. Several `If-None-Match` header lines are joined with commas before that comparison. A cover change, a membership change, a delete and a restore all change the hash. An old client ignores `epoch` and the header. **Additive — no `ProtocolVersion` bump.** Advertised by `playlistListRevision`.

`deletedIds` *(additive, `omitempty`, since v1.10)* lists the ids of **tombstoned** playlists — deleted via `DELETE /v1/playlists/{id}` and not since revived. It is the explicit delete-propagation signal: on its next sweep a client removes its local copy of a listed id **only when that copy is in the synced state** (the client knows this bridge had it). Clients must **never infer deletion from a summary's absence** — an id missing from `playlists` and from `deletedIds` means nothing. Pre-feature bridges omit the field; older clients ignore it.

**Reviving a tombstone.** An identical body (name and items; the stamp is not part of the body) never revives a deleted playlist, and the `200` returns the stored stamp with nothing written. That holds once the playlist's content has been erased too (below): the bridge keeps a digest of the name and items it erased, and judges an identical body by it. That check comes before the base is compared, so an identical body with a base that is not the stored stamp is also `200` and writes nothing, live or deleted. A live playlist that omits `baseLastModifiedAt` is not this check: the stamp guard still applies, so an identical body with an older stamp is `409` `stale` and one with a newer stamp stores that stamp. A matching base (`baseLastModifiedAt` equals the stored stamp) with a different body revives. `DELETE` does not move `last_modified_at`, and `updated_at` is the bridge's delete time, so comparing the client's base with `updated_at` would refuse every base that matches the stamp the client holds. The stored stamp is the client's when it is strictly greater, otherwise the stored stamp plus one nanosecond. A base that is not the stored stamp, with a different body, is `409` `base_mismatch` and does not revive. `server` is the stored playlist, and `server.deleted` is `true` when that row is tombstoned. A following PUT that sends that document's stamp as its base, with a different body, revives. A PUT with no base still revives when the body differs and the client stamp is not strictly older than the stored one. **Additive — no `ProtocolVersion` bump.**

**What a deleted playlist keeps.** `DELETE` sets a flag and leaves the name and the items in place for 30 days. The bridge's first daily pass after that erases both from its database and keeps the id, the stored `lastModifiedAt`, the time of the delete and a digest of what it erased. A client sees no difference: the id stays in `deletedIds`, the list and its `ETag` are the same bytes before and after, no event is published, and a `PUT` for that id is answered as for any deleted playlist, but for the empty `server` of a `base_mismatch` (above). **No `ProtocolVersion` bump.**

An id can also **leave** `deletedIds` without any client having written to it. Until the content is erased, the bridge's operator console can lift the flag again (Playlists → *Recently deleted*). A restored playlist returns to `playlists` with its stored `lastModifiedAt` **unchanged**: the operator undid a delete, they did not author a new version, so LWW still resolves exactly as it would have had the delete never happened. Clients need no new code for this — it is indistinguishable from a revive by `PUT`, and the id simply imports again on the next sweep. Two consequences worth knowing: a client holding its own **queued/pending delete** for that id will retry it and re-tombstone the playlist (drop the pending record once the bridge has answered, rather than replaying it against a later listing), and a custom cover uploaded for the playlist is **not** restored — `DELETE` unlinks it, so a restored playlist falls back to the auto-mosaic until one is uploaded again.

**`GET /v1/playlists/{id}`** — the full playlist (same shape as the `PUT` body) for restore, regardless of which device backed it up. `404 not_found` if the id is unknown or was deleted (on pre-`playlistsCrossDevice` bridges, also when it's owned by another device).

**`DELETE /v1/playlists/{id}`** — tombstone; propagates the delete to the user's other devices on their next sweep. `200 { "id": "…", "deleted": true }`, or `404 not_found` if no live row matched.

### Playback history (additive, since v1.6; readable feed since v1.7)

Opt-in, owner-visible playback telemetry. Uploads require the `X-Device-Token` header; each event is attributed to the uploading device. History is **user-wide**: it aggregates listening across every paired device and is surfaced in the admin console plus — on bridges advertising the `playbackHistoryRead` flag — the authenticated `GET /v1/history` feed below. The read feed is an **operator / third-party surface**: the iOS app uploads history but ships no listening-history reader, so today's consumers are the admin console's histograms and any bearer-holding tooling the operator points at the feed. It never leaves the operator's host except to the operator's own paired clients. Upload is advertised via the `playbackHistory` flag in `/v1/health.features`; pre-feature bridges return `404`. iOS queues events offline-first and drains them in batches.

**`POST /v1/history/batch`** — bulk-insert events:

```json
{
  "events": [
    {
      "path": "Diana Krall/Live/01 Romance.flac",
      "startedAt": 1730000000000000000,
      "durationUsed": 184.5,
      "codec": "FLAC",
      "variantId": "upscaled-v2-176400-24",
      "outputTarget": {
        "interfaceType": "USB-DAC",
        "deviceName": "Chord Mojo 2",
        "outputRate": 176400,
        "isDoP": true
      }
    }
  ]
}
```

`path` is the file path on this bridge (the original-case `bridgeOriginalPath`); required. `startedAt` is **UnixNano (UTC) integer**. `durationUsed` is seconds actually listened (a JSON number / float — fractional skip seconds are preserved server-side). `codec` / `variantId` / `outputTarget` are optional; `interfaceType` ∈ `CarPlay` / `USB-DAC` / `Bluetooth` / `BuiltInSpeakers` / `Unknown`. Body capped at 4 MiB.

**Response** `202 Accepted`:

```json
{ "accepted": 11, "dropped": 1 }
```

The handler **drops, never faults,** events with an empty `path`, a non-positive `startedAt`, or a non-finite / negative `durationUsed` — one corrupt event never rolls back the rest of the device's stats. `dropped` counts them.

**`GET /v1/history?limit=&after=`** *(additive, since v1.7; advertised via the `playbackHistoryRead` flag)* — the cursor-paged, all-devices listening-history feed, newest first. Bearer-authenticated; the `X-Device-Token` header is **not** required (the feed is user-wide by design — every paired device belongs to the operator). Any paired client *can* read it, but the iOS app currently does not — this feed exists for operators and third-party tooling. `limit` defaults to 200, max 1000; `after` is the `nextCursor` from the prior page (omit for the first page).

**Response** `200`:

```json
{
  "events": [
    {
      "path": "Diana Krall/Live/01 Romance.flac",
      "startedAt": 1730000000000000000,
      "durationUsed": 184.5,
      "codec": "FLAC",
      "variantId": "upscaled-v2-176400-24",
      "outputTarget": { "interfaceType": "USB-DAC", "deviceName": "Chord Mojo 2", "outputRate": 176400, "isDoP": true },
      "deviceId": "9f86d081884c7d65",
      "deviceName": "Arseni's iPhone"
    }
  ],
  "nextCursor": 1841
}
```

`deviceId` / `deviceName` attribute the event to the **playing device** (`outputTarget.deviceName` remains the output hardware). For an uploaded event, that is the uploading device the attribution above names: `deviceId` is the first 16 lowercase-hex chars of `SHA-256(deviceToken)` — a stable, non-reversible display id; the raw recovery token never appears on the wire. A client can hash its own token the same way to mark "this device". `deviceName` is the registered display name, empty if the device never registered one. An event the bridge's own player records has no uploading device and is attributed to the player's reserved local attribution, `bridge:engine`, which no device token can be and no device registers: its `deviceId` is `6d0a807675ddf5ac`, the same hash of `bridge:engine`, and its `deviceName` is empty. The player records such events only where the operator opts in to its local history (`output.player.localHistory`, off by default), and records none in this release, where that opt-in is inactive. `historyEventId` is optional: present where an event was recorded with one, and absent on a legacy row, recorded without one, as every event `POST /v1/history/batch` stores is. The feed runs newest stored first, by an id the bridge gives each event as it stores it. A full page, one holding as many events as the effective `limit` (the `limit` asked for, 200 when it is omitted, 1000 when more is asked for), returns its last event's id as `nextCursor`, never `0`, even when no event lies beyond it (pass it back as `after`); only a short or empty page returns `0`, meaning the feed is exhausted, so a feed whose length is a multiple of the limit ends with an empty page. `400 bad_request` on a non-positive `limit` or negative/non-integer `after`; `404 playback_history_not_supported` when the feature is off.

### Smart playlists (additive, since v1.9)

Server-generated dynamic "smart" playlists derived **entirely on the operator's own host** from the playback history + offline analysis already described above — no transcoding, no external service, nothing leaves the box. On by default since 0.2.0; `smartPlaylists.enabled: false` in `bridge.yaml` turns it off; advertised via the `smartPlaylists` flag in `/v1/health.features`. Pre-feature (or feature-off) bridges return `404` from the route. `ProtocolVersion` stays `1` (a new endpoint + a new health flag, no change to any existing shape).

The bridge regenerates the families on a daily cadence into a server-side cache **distinct from the `/v1/playlists` backup store** (these are ephemeral/derived, never device-authored, no LWW). Only **populated** families appear — a family below its minimum-track threshold is omitted, so a brand-new library or one with analysis disabled simply returns fewer (or zero) playlists. Families:

| `kind` | Source | Notes |
|---|---|---|
| `heavyRotation` | history (last ~14d) | most-played, qualifying plays only (≥ 30s listened) |
| `favorites` | iOS favorites backup | the tracks the user hearted (bridge-**local** entries only — foreign references never count toward the ≥ 5 floor); Camelot-harmonic flow when `analysis.enabled` and enough of the pool carries a key, else a deterministic weekly shuffle |
| `driveMix` | history (CarPlay-only, last ~60d) | most-played over CarPlay (`iface_type = "CarPlay"`); a wider window than Heavy Rotation so occasional drives still populate it |
| `onRepeat` | history (last ~30d) | "sustained obsession" — paths played on ≥ 3 distinct days that each carried ≥ 2 qualifying plays (so ≥ 6 in total); **carries hysteresis** (surfaces at ≥ 12 tracks, stays visible while ≥ 8) |
| `forgottenFavorites` | history | loved long ago, untouched in the last ~30d |
| `recentlyPlayed` | history | distinct tracks, newest first |
| `autoMix` | analysis (key + tempo) | Camelot-wheel harmonic flow, level-matched via ReplayGain; **requires `analysis.enabled`** |
| `dailyMix` | history + analysis | ~70% familiar + ~30% discovery; discovery leg requires `analysis.enabled` |
| `timeOfDay` | history (by hour) | the device's current-local-hour habit (see `local_hour` below) |
| `artistDeepCuts` | history + library | tracks unplayed in the last ~90d, drawn from artists with ≥ 3 plays in the last ~30d (per-artist cap 3); rotates weekly by UTC ISO week |
| `liftOff` | analysis | bpm ≥ 120 AND replaygain ≤ -8 dB (loud, fast mood band); rotates weekly; **requires `analysis.enabled`** |
| `windDown` | analysis | bpm ≤ 90 AND replaygain > -6 dB (quiet, slow mood band); rotates weekly; **requires `analysis.enabled`** |
| `finishLine` | history (sessions) | tracks chained to the user's average listening-session length |
| `christmas` | library tags (genre, album, title) | the library's Christmas music, played or not: ≥ 15 tracks from ≥ 3 albums or ≥ 3 artists, at most 100; **served from 1 December to 5 January (UTC) only** (below) |

**`GET /v1/smart-playlists?local_hour=<0-23>`** — the populated families, served from the cache. Bearer-authenticated; the `X-Device-Token` header is **not** required (user-wide, like `GET /v1/history`). The optional `local_hour` is the device's current local hour, used **only to title** the `timeOfDay` family (the bucket itself is the server's current UTC hour — the same instant); omit it and the stored title is kept. A `timeOfDay` family with no listening habit around the current hour is omitted from that response.

**Response** `200`:

```json
{
  "refreshedAt": 1730000000000000000,
  "playlists": [
    {
      "slug": "heavy-rotation",
      "kind": "heavyRotation",
      "title": "Heavy Rotation",
      "subtitle": "Your most-played lately",
      "modalRateHz": 96000,
      "energy": [0.31, 0.62, 0.88, 0.54, 0.41],
      "refreshedAt": 1730000000000000000,
      "items": [
        { "position": 0, "path": "Diana Krall/Live/01 Romance.flac", "title": "Romance", "artist": "Diana Krall" }
      ]
    }
  ]
}
```

`slug` is the stable per-family id a client binds a homepage row to. `items` reuse the playlist-backup item shape (`position` + `path` + render-fallback `title`/`artist`); the client resolves `path` to its local library track exactly as it does for a restored backup. On a bridge that advertises `wavpackApe`, an item of a format the request does not declare in `X-Bridge-Formats` is left out of its family and the positions after it close up, a family left with no item is not sent, nor a `christmas` family left below its floor (below; Client formats, under `GET /v1/manifest`), and the response varies on that header. Top-level `refreshedAt` is the newest family's generating-run timestamp (UnixNano). Unknown future `kind` values should be tolerated (rendered generically) so older clients survive added families. `404 smart_playlists_not_supported` when the feature is off.

**`christmas`** (slug `christmas`, additive) is the one seasonal family: the library's Christmas music, chosen by each track's own tags (a genre, an album title or a carol's title; never the artist's name), so it needs no plays, hearts or analysis. The bridge builds it all year and serves it from **1 December 00:00:00 to 5 January 23:59:59 UTC**, decided at each request from the bridge's clock, never from when the cache was built: outside that window the response leaves it out, and the top-level `refreshedAt` counts only the families it carries. What that promises: the bridge stops serving the family on 6 January; a client that is offline, or inside its own refresh throttle, keeps what it last fetched until its next successful refresh, since nothing in the family's shape says when it ends. Its floor, at least 15 tracks from at least 3 albums or at least 3 artists, holds for what each request is sent: each response's items are picked for the formats it declares (`X-Bridge-Formats`), the tracks every request is served first and then the declared WavPack and Monkey's Audio tracks, the two formats in turn, up to 100, with one track each of three albums (or, failing that, of three artists) first, so the cap keeps the spread those tracks hold; a response whose pick falls below the floor leaves the family out. An older client renders it generically, as any unknown `kind`. **Additive — no `ProtocolVersion` bump.**

Each family MAY carry **`imageHash`** (additive, omitted when absent) — the SHA-256 hex of an operator-uploaded custom cover, served at **`GET /v1/smart-playlist-image/{slug}`** (bearer-authed, `image/jpeg`, `404` when none). The client prefers the custom cover and falls back to its auto-generated mosaic when `imageHash` is absent; treat the hash as an opaque cache key (a re-upload changes it). The same `imageHash` field + a parallel **`GET /v1/playlist-image/{id}`** endpoint are additive on the playlist-backup DTOs (`GET /v1/playlists` summaries + `GET /v1/playlists/{id}`). Operators set/replace/remove covers via the loopback admin API (`POST`/`DELETE /api/smart-playlists/{slug}/cover` and `/api/playlists/{id}/cover`, base64-JSON body). Covers are normalized server-side to ≤600 px JPEG; a deleted playlist's cover is pruned automatically. **Additive — no `ProtocolVersion` bump.**

Each family MAY also carry **`energy`** + **`modalRateHz`** (both additive, omitted when absent) — the server-derived inputs for a client's "waveform-signed cover" halo. `energy` is the mix's normalized **0…1** loudness contour: one element per member track (down-sampled to ≤48), mapped **linearly** from each track's ReplayGain across a clamped `[−24 dB, 0 dB]` window (`−12 dB → 0.5`); it is omitted when fewer than half the members are analyzed (the client renders its own seeded waveform instead). `modalRateHz` is the mix's modal sample rate (ties broken toward the **highest** rate, biasing the halo's glow color toward high-res); `0`/absent means "unknown — use a fixed family color". Both are decorative — a client that ignores them renders a plain cover. **Additive — no `ProtocolVersion` bump.**

### `GET /v1/playlist-files` (additive; `playlistFiles`, paged with `playlistFilesPaged`)

The `.m3u` and `.m3u8` files in the library, as the bridge's index read them. **Read-only**: the bridge never writes a playlist file, and no route changes one. This is a feed of its own, not the playlist backup: its playlists follow their files, no device authors them, so they carry no `lastModifiedAt`, no epoch and no tombstones. Advertised via the `playlistFiles` flag in `/v1/health.features`; a bridge without it answers `404` `playlist_files_not_supported`. The feed is **paged** (see Paging) on a bridge that also advertises `playlistFilesPaged`; one with `playlistFiles` alone answers the whole feed as one document without `version` or `nextCursor`, in which a file past that document's 8 MiB budget came back `tooLarge`, so a client that imports from the feed asks for both flags. Bearer-authenticated; the `X-Device-Token` header is not required (user-wide). Served on every bridge, a demo bridge included: it is library data. **Additive — no `ProtocolVersion` bump.**

**What is read.** Every file a scan walks whose name ends in `.m3u` or `.m3u8`, in any case, except a dot-file or one under a directory the walk skips. A playlist file is never a track. A scan reads a file once, and again only when its size or mtime changes or the bridge's parser does; a file a scan cannot read keeps what was read before. A removed file leaves the feed after the same missing-count grace as a track (`scanner.deleteAfterMissingScans`, 3 scans by default), and a removed root's files leave with its tracks. A file of 2,000,000 bytes or more is not read (the iOS importer's own cap), and the entries of a file holding more than 100,000 entry lines are not kept: both are listed with `tooLarge`.

**The parse** is the iOS importer's (`PlaylistImport`), held to the table both repos share (`playlist-parse-cases.tsv`): a UTF-8 BOM at the start dropped as bytes; the whole file decoded as UTF-8, else Windows-1252, else ISO-8859-1; lines ending at LF, CR, CRLF, U+0085, U+2028 and U+2029, each trimmed; a blank line, or one starting with `#` (`#EXTM3U`, `#EXTINF`, any directive), is no entry; `\` folded to `/`. The path rule: a drive-letter path (`C:/…`) is not placed; a line starting with `/` is taken from the manifest root; any other line containing `://` (a URL) is not placed; anything else is relative to the playlist's folder. `.` drops, `..` pops, and a `..` with nothing left to pop puts the line outside the manifest root even when later segments come back down. The manifest root is the whole bridge as one share: with several roots it is above the roots' folder names, so a line may climb out of its own root into another. The rule itself neither normalizes Unicode nor folds case.

**Members** are resolved when the feed is asked, against the tracks the bridge holds then, so a track indexed after its playlist file was read is a member with no new read of the file. A placed line names the track at its exact bytes, else the one track whose path matches it with case and Unicode composition folded; when two or more match that way, the line is unresolved. A track the duplicate filter suppresses is served as the one served copy of its group the request takes, whatever the suppressed track's own format; with none, or several (a DSD and a PCM edition each keep one; a WavPack and a Monkey's Audio copy, to a request that declares both), the line is unresolved. Members are manifest paths, exactly as `GET /v1/manifest` names the tracks. On a bridge that advertises `wavpackApe`, a line naming a served track of a format the request does not declare in `X-Bridge-Formats` is unresolved, as it was before the bridge indexed that format (a suppressed one is its group's copy the request takes, as above), the album-folder rule below counts only the folder's tracks the request takes, the `version` names the declared formats (Client formats, under `GET /v1/manifest`), and the response varies on that header.

**Album-folder playlists are not listed.** A ripper's per-album playlist only repeats its album, so the bridge leaves it out by the same rule the iOS importer applies to a share (its `AlbumFolderPlaylist.isAlbumPlaylist`). A playlist file's entries are its lines the path rule places; a line the rule drops (a URL, a drive letter, a climb above the root) is no entry. The file is an album playlist, and is not listed, only when all four hold:

1. it has at least one entry;
2. **every** entry names a track at exactly that path, byte for byte: an entry that resolves to nothing, or only through the case-and-composition fold, keeps the file listed (an unresolved line may be a file a scan could not read);
3. every entry's parent folder is the playlist's own folder, compared by bytes: a track in a subfolder is not in the folder;
4. the tracks the entries name are exactly the tracks directly in that folder, order and repeats ignored.

A track here is any track the bridge has indexed, a suppressed duplicate included (the folder's files, as a share lists them), and the rule reads the tracks the lines name, before the duplicate mapping above.

**A file is judged at all only on whole evidence about its folder** (the iOS importer's own gate): the last scan that saw the file saw that folder whole, meaning no failed or cut-short read of it or of a folder above it, no entry in it the scan could not see (a link it could not follow, a subfolder it could not read), and a track for every audio file the scan found directly in it. Without that evidence the bridge's tracks can under-count the folder (a new file it could not index), and an ordinary playlist naming the indexed tracks would meet term 4, so the file is listed. The evidence is a finished scan's: a scan in progress only adds tracks to a folder before it judges the folder again, which can only take a file out of the rule. A file listed for want of evidence leaves the list once a scan sees its folder whole and the four terms hold.

**Paging** (`playlistFilesPaged`). The feed is read a page at a time, in byte order of `path`. The first page is the request with no `after`; each page but the last carries `nextCursor`, and the next page is `GET /v1/playlist-files?after=<nextCursor>`. The last page has no `nextCursor`. A cursor is opaque, unpadded base64url that needs no escaping: pass it back as it came. It is signed with a key the bridge draws at start, so one it did not make (edited, cut short, made up) or made before it restarted answers `400` `bad_request`, and the client starts again from the first page.

- **`version`** is on every page: the same on every page of one consistent read, and different after any change a page could show (a playlist file read anew, added, removed or touched; a track indexed, removed or renamed; a duplicate stamp moved; a file's folder evidence; `complete`; a bridge update; a restore). An enrichment write to a track moves none of these and leaves it as it was.
- **The restart rule.** A cursor carries the version it was made at. A page asked for with a cursor of another version answers `410` `playlist_files_stale`, and the client starts again from the first page. A read that reaches the last page with no `410` saw one state: every page at one version, every listed file in exactly one page, in path order. A client that keeps the first page's `version` can also tell, at its next poll, whether anything changed. A scan that indexes new tracks or removes gone ones moves the version as it goes (one that finds nothing new does not, and neither does enrichment), so a client that meets a `410` while `/v1/health` reports `scanState.isScanning` waits for the scan to end, or for the next `library.changed`, before it walks again; otherwise it backs off before restarting rather than retrying at once.
- **The page bound.** A page holds the files that fit its budget, taken in path order: a file costs its path and its name in the bytes the JSON writes them in (escapes included) and 112 more, and each of its entries its JSON bytes plus 4, never less than the file takes in the JSON, against 8 MiB a page. A file that does not fit what is left starts the next page, so the budget never makes a file `tooLarge`. A page holds at least one file (only the one page of an empty feed holds none), so a file larger than a page has a page to itself; the per-file caps above bound it. An album-folder playlist is left out of whichever page its path falls in.

**Response** `200` (gzip when the client accepts it), a feed of two pages. `GET /v1/playlist-files`:

```json
{
  "version": "5f2c0b8e1d9a7c36",
  "complete": true,
  "playlists": [
    {
      "path": "Playlists/Road Trip.m3u8",
      "name": "Road Trip",
      "mtime": "2026-10-16T09:12:44.123456789Z",
      "members": ["Artist/Album/01 One.flac", "Artist/Album/02 Two.flac", "Artist/Album/01 One.flac"],
      "unresolved": ["../Missing/03.flac", "http://example.com/stream.mp3"]
    }
  ],
  "nextCursor": "NWYyYzBiOGUxZDlhN2MzNgBQbGF5bGlzdHMvUm9hZCBUcmlwLm0zdTg"
}
```

then `GET /v1/playlist-files?after=NWYyYzBiOGUxZDlhN2MzNgBQbGF5bGlzdHMvUm9hZCBUcmlwLm0zdTg`, the last page:

```json
{
  "version": "5f2c0b8e1d9a7c36",
  "complete": true,
  "playlists": [
    { "path": "Playlists/Workout.m3u", "name": "Workout", "mtime": "2026-10-01T08:00:00Z", "members": [], "unresolved": [], "tooLarge": true }
  ]
}
```

- `version` — always present; see Paging. Opaque: compare it, never parse it.
- `complete` — always present. `true` once a full scan has accounted for every playlist file it saw (read it, kept it from an earlier read, or listed it `tooLarge` past a cap) since the index was created (the bridge update that adds this route) or emptied (a single↔multi root flip). While it is `false` the pages can lack files the library holds, so a client must not read a file missing from them as removed. Once `true` it stays so; a file then leaves the feed only as a removed file does, after the grace above. It is part of `version`, so every page of one read agrees on it.
- `playlists` — this page's listed playlist files, in byte order of `path`; `[]` only on the one page of an empty feed.
- `nextCursor` — present on every page but the last: the `after` of the next page.
- `path` — the file's manifest path: library-relative, `/`-separated, no leading `/`, the root's folder name first on a bridge with several roots.
- `name` — the file name without its last extension: the name the iOS app gives a playlist it imports from a share.
- `mtime` — the file's modification time when the bridge read it, UTC.
- `members` — the members, in file order, duplicates kept. Always an array.
- `unresolved` — every entry line that is no member, in file order, as parsed (trimmed, `\` folded): a line the path rule cannot place, and a placed line no served track answers. Always an array. How the two lists interleave is not kept.
- `tooLarge` — present, and `true`, only when the file is past one of the per-file caps above (2,000,000 bytes, more than 100,000 entry lines): its entries are not served, and both lists are empty, which says nothing about what the file holds. A page's budget never sets it.

Each page carries a strong `ETag`, the SHA-256 hex of that page's JSON (its `version` and `nextCursor` included), quoted. `If-None-Match` is compared as for `GET /v1/playlists`: comma-separated validators, weak comparison, several header lines joined with commas, `*` always matches; a match is `304` with an empty body and the same `ETag`. Because members resolve at each request and `version` moves with any change a page could show, a page's hash moves when its answer does. A change to the index outside a full scan publishes `library.changed` through the library debounce (see `GET /v1/events`).

Errors: `400` `bad_request` ("after is not a cursor this bridge gave; start from the first page"); `401` `unauthorized`; `404` `playlist_files_not_supported`; `410` `playlist_files_stale` ("the playlist files changed since this cursor; start again from the first page"); `500` `internal` ("the bridge couldn't read its playlist files"), whose message never carries the cause.

### Favorites (additive, since v1.10; revisions since the `favoritesRevisions` health key)

A user-wide **singleton** backup document for the iOS Favorites feature (favorited tracks + albums). The bridge is a safe, NOT a player of this data: foreign entries (tracks living on another bridge / SMB / local / UPnP) are stored as opaque references the bridge never resolves or serves — iOS re-resolves them locally on restore. Advertised via the `favorites` flag in `/v1/health.features`; pre-feature bridges return `404` (`favorites_not_supported`) from both routes. Bridges that store a revision and tombstones also advertise `favoritesRevisions`. Both routes require the `X-Device-Token` header (writer provenance on PUT; keeps the device-registration binding fresh). `ProtocolVersion` stays `1` — **additive, no `ProtocolVersion` bump.**

**`GET /v1/favorites`** — the full document, readable from ANY paired device (user-wide, like playlists). A bridge that has never stored favorites returns an **empty document** (`lastModifiedAt: 0`, `revision: 0`, and an `epoch`) — singleton semantics, never a 404-as-missing; 404 is reserved for feature-off. `revision` is `0` only in that never-stored state.

**Document shape** (GET, and the `server` object inside a revisioned `409`):

```json
{
  "epoch": "7f3c1a9e4b20d8aa11c0e6f54d2b7091",
  "revision": 8,
  "lastModifiedAt": 1754500000000000000,
  "tracks": [
    { "path": "Artist/Album/01 Song.flac", "favoritedAt": 1754400000000000000 },
    { "originFingerprint": "smb", "originPath": "/music/x.flac",
      "title": "X", "artist": "Y", "favoritedAt": 1754300000000000000 } ],
  "albums": [
    { "albumArtist": "Artist", "album": "Album", "year": 2001,
      "favoritedAt": 1754200000000000000 } ],
  "tombstones": [
    { "path": "Artist/Album/02 Gone.flac", "removedAt": 1754500000000000000 } ],
  "albumTombstones": [
    { "albumArtist": "Artist", "album": "Old Name", "year": 2001,
      "removedAt": 1754500000000000000 } ]
}
```

`epoch` is 32 hex characters, minted with the backup-epoch row and replaced by `bridge restore`. `revision` increases by one on each accepted change, including a legacy PUT that changed the document and including tombstone garbage collection. Clients never invent either value. On this path `lastModifiedAt` is the bridge clock at the accept; it is not the guard. An old client reads `tracks` and `albums` only, which is why tombstones never sit inside them: the installed 2.1 app would union a parked tombstone back into a heart.

Track entries are **strictly local-XOR-foreign** (the playlist-item predicate): a local entry sets ONLY `path`; a foreign entry sets BOTH `originFingerprint` (the owning bridge's cert fingerprint, or a `local`/`smb`/`upnp`/`mpd` sentinel, opaque as the playlist section describes) AND `originPath`, with optional `title`/`artist` render fallback. Every live entry carries `favoritedAt` (UnixNano > 0 — the client's heart time and recency sort key). Album entries key on the display triple (`albumArtist`, `album`, `year`); `year` 0/absent means "no year". Tombstones use the same identity and live in the two arrays, never inside `tracks` or `albums`. A foreign tombstone carries `originFingerprint` and `originPath` (`omitempty` on a local one). `removedAt` is the bridge clock when that tombstone was accepted. The server normalizes on PUT: backslashes become slashes on both path fields, then a single leading `/` is stripped from **local** `path` values only (they join the bridge's slashless track index; a foreign `originPath` stays opaque). Duplicate entries within one payload are deduplicated last-wins, keyed `path` | (`originFingerprint`, `originPath`) | (`albumArtist`, `album`, `year`), and tombstones the same way. Body cap 16 MiB; 50,000 track entries and 10,000 album entries, and tombstones count toward those caps. A legacy PUT that would push the merged document past those caps is still `200`: existing keys are kept first, then incoming keys in body order, until the cap. There is deliberately **no DELETE route**.

**Conditional GET.** Strong `ETag: "<epoch>.<revision>"` (quoted). `If-None-Match` is RFC 9110: comma-separated validators, weak comparison (a `W/` prefix does not matter), any match returns `304` with an empty body and the same `ETag`. Several header lines are joined with commas before that comparison. `*` matches only when a document has been stored and does not match a never-stored bridge, which returns `200`. The `304` is decided from the epoch and the revision, before any track or album row is read. `GET` does not collect tombstones and does not take the store's writer lock. An `epoch` different from the client's snapshot, or a `revision` lower than it, is a client reset, not a merge. The iOS app builds its `If-None-Match` from its snapshot's epoch and revision rather than from a stored header, and does not apply a `200` whose body lacks either.

**`PUT /v1/favorites`** — `lastModifiedAt` is required and ignored as the guard. The revisioned body adds `baseRevision` plus the tombstone arrays:

```json
{ "baseRevision": 7, "lastModifiedAt": 1754500000000000000,
  "tracks": [], "albums": [], "tombstones": [], "albumTombstones": [] }
```

The body is the full document the client wants stored.

| Result | When | Body |
|---|---|---|
| `200` | `baseRevision` equals the stored revision, or the normalized body already equals the stored document | `{ "stored": true, "epoch": "<epoch>", "revision": <current> }`. The revision bumps only when the document changed. An identical retry does not bump. |
| `409` `stale` | `baseRevision` is present, is not the stored revision, and the body differs | The full current document in `server`. Nothing is written. |
| `400` | A key is both live and tombstoned, a track breaks local-XOR-foreign, a cap is exceeded, `lastModifiedAt` is missing or not positive, a `favoritedAt` is not positive, an album entry has no `album` or a negative `year`, a path is empty after normalization, `X-Device-Token` is missing (`device_token_required`), or `baseRevision` is present and negative (`base_revision_required`) | |
| `404` | Feature off | `favorites_not_supported` |

Every `200` and `409` carries the current `ETag`. A revisioned live set replaces the stored live set, and the tombstone set is replaced too: a stored tombstone the body leaves out is deleted. A tombstone already stored keeps its `removedAt`; one for a key the bridge held live gets the accept time. A tombstone whose key is neither live nor already tombstoned is dropped, and that omission does not by itself bump the revision when the rest matches. A key moves from tombstoned back to live only on this path. Garbage collection commits before the compare-and-swap (below), so a collection can turn a `baseRevision` that was current into a `409`.

**Legacy PUT (no `baseRevision`).** This is what a client that does not know `favoritesRevisions` sends, including the installed 2.1 app. The write is **additions only**, and the answer is **`200` with the current `epoch` and `revision`**. Never `409`. A live entry is inserted, or keeps the earlier `favoritedAt` when that key is already live. A tombstoned key stays tombstoned. A key the body omits is left as it is: a legacy save cannot remove, and it cannot clear the document. Tombstone fields on a legacy body are ignored. Every legacy save, an unchanged one included, records `legacy_put_at` for the device token. A merge that would pass 50,000 tracks or 10,000 albums is still `200`; existing keys stay, then incoming keys in body order, until the cap, which leaves room for the tombstones already stored (50,000 tracks minus those tombstones, and 10,000 albums the same way). A revisioned echo counts live entries and tombstones together. If the document changed, `revision` bumps. An identical retry does not. A `409` whose body decodes as `stale` re-arms a 2.1 flush and loops, including during playback, so this path does not return one, and any future refusal of such a PUT carries no `server` key.

**Garbage collection.** Collection runs on a save, under the store lock, before the compare-and-swap. A `GET` does not collect. A tombstone is deleted when `removed_at` is at least 90 days before the bridge clock and no device row has `legacy_put_at` more recent than that cutoff (a `legacy_put_at` equal to the cutoff does not block; one later does). Exactly 90 days is eligible. Collection bumps `revision` once when it deletes anything. A later PUT that still carries a collected key's tombstone stores the document without it. While a 2.1 device is still saving, its `legacy_put_at` keeps every tombstone: that save would otherwise re-send the removed heart, and the tombstone is what drops it. A device-sync row whose token has no registration is deleted with the registration reaps.

**After collection (the residual the retention window accepts).** Once those rows are gone, a legacy save can insert the key again, because a legacy save only skips keys that are still tombstoned. A client whose snapshot still tombstones the key, and whose `baseRevision` predates the collection, reads that live entry as a re-heart. Ninety days, with the legacy-writer pin, is the window that keeps a 2.1 phone from resurrecting a heart the moment it next saves; it does not keep the tombstone forever.

**An old app against this bridge** union-merges only when it sees `409`, which the legacy path does not return, so it treats the `200` as success. Its removals do not propagate, and two such saves can no longer wipe each other. **A new app against a bridge with no `favoritesRevisions` key** stays on the older whole-document last-write-wins path below.

**Whole-document path (a bridge without `favoritesRevisions`).** Such a bridge replaces the document **wholesale** under a last-write-wins guard on `lastModifiedAt` (client wall-clock UnixNano): a stored value **strictly newer** than the incoming one is `409` `stale`; **equal is accepted** (an idempotent re-push after a partial multi-bridge flush). An empty set is a valid document, and unfavorites propagate by that full-set replace. The `409` body carries the FULL server document:

```json
{ "error": "stale", "message": "server copy is newer",
  "server": { "lastModifiedAt": 1754600000000000000, "tracks": [], "albums": [] } }
```

On this path (what the iOS app does there, and what 2.1 does everywhere) a `409` means another device replaced the document since this device last synced. The client **union-merges** the returned server copy into its local set (earliest non-nil `favoritedAt` wins per entry), re-stamps its `lastModifiedAt` monotonically past the server's, and re-pushes, at most one immediate retry per flush cycle. It never accepts a stale answer as done, and a restore or merge never REMOVES entries there. The residual: conflict-free push-over-push leaves the server holding the last writer's snapshot until the other device's next push (`409` → union) or restore re-converges. The revision path closes this between clients that use it (the iOS repo's `docs/CrossDeviceSync.md` §2, §4–§6).

**iOS client convention on the revision path** (`FavoritesService` + `FavoritesRevisionSync.swift`):

- The client keeps, per bridge, a **snapshot** of the document it last synced (epoch, revision, live entries, tombstones) and a separate **journal** of local changes not yet acknowledged. The journal records the LAST action per key: an un-heart drops a pending re-heart and the reverse.
- It fetches conditionally at launch, on foreground, when the network returns, on a `favorites.changed` event, and after the 2 s debounce that follows a heart. A pull that merges to the server's document does not PUT; one that differs PUTs with `baseRevision` set to the revision just read, and on `409` merges once more against the `server` document and retries once, without re-arming the debounce. A `200` without an `epoch` and `revision` is a failure: the journal and snapshot are left as they were.
- The merge is three-way (base snapshot, local side, server): a removal is a journal entry, never an absent heart; an addition is inferred only for a key absent from the base; a key the base holds tombstoned and the server holds live is another device's re-heart and is applied, unless this device's user un-hearted it since the base, in which case the tombstone wins the tie. The full rule list is the iOS repo's `docs/CrossDeviceSync.md` §5.
- A bridge the client has never synced on this path, a snapshot it cannot read, a restore, and a reset (a changed `epoch`, or a `revision` lower than the snapshot's) take the **adopt pass**: the client discards its snapshot (keeping its journal), the server document becomes the base, its tombstones are applied locally, and only journaled removals are published.

### `POST /v1/pairing/requests` (additive, since v1.2)

Submit a join request that surfaces in the bridge admin web console as a pending entry. The admin reads the verification code off the iOS device's waiting screen, then approves or declines. iOS polls `/v1/pairing/{requestId}` for the verdict.

**Authentication**: none on this endpoint. iOS generates a 32-byte cryptographic random `pollSecret`, base64url-encodes it (no padding, 43 chars), and submits its SHA-256 hash here. See "pollSecret wire encoding" in the Authentication section above for the full canonical form.

**Request body**:
```json
{
  "deviceName": "Arseni's iPhone",
  "clientVersion": "1.4.0",
  "pollSecretHash": "<64-char lowercase hex SHA-256 of the base64url-encoded pollSecret>",
  "deviceToken": "<optional: client's durable recovery token, lowercase hex>"
}
```

`deviceToken` (additive, optional) is the iOS client's durable, device-local recovery token (stored in the Keychain, NOT iCloud-synced, surviving app reinstall). Supplying it at join time lets the bridge bind the device's registration — and reattach any prior playlist backups / playback history scoped to that token — the instant the operator approves, with the real device name attached. Pre-feature clients omit it; the binding then forms on the device's first authed request via the `X-Device-Token` header (below). The bridge never echoes it back on the wire.

**Response** (`201 Created`):
```json
{
  "requestId": "<12-hex chars>",
  "verificationCode": "412593",
  "ttlSeconds": 300,
  "bridgeStartedAt": 1735689600123
}
```

`bridgeStartedAt` is Unix milliseconds of bridge process start. iOS observes it on this response and on every subsequent poll; a value change between calls means the bridge restarted mid-pairing and iOS surfaces a terminal "bridge restarted" state instead of blindly retrying.

**Response** (`400 Bad Request`): `bad_request` — `deviceName` empty or `pollSecretHash` is not exactly 64 hex chars.

**Response** (`503 Service Unavailable`): `queue_full` — bridge has hit the in-flight pending cap (16 by default). The admin sees the queue full of garbage and can mass-decline.

**Response** (`404 Not Found`): `pairing_not_supported` — bridge build doesn't support tap-to-pair (older release, or the route is unregistered). iOS treats this as "fall back to manual entry."

### `GET /v1/pairing/{requestId}` (additive, since v1.2)

Poll for the verdict on a pairing request.

**Authentication**: `Authorization: Bearer <pollSecret>` — the base64url-encoded textual form (43 chars, see "pollSecret wire encoding" above) submitted at request creation. The bridge applies SHA-256 to the bytes of the bearer string and constant-time-compares against the stored hash.

**Response** (`200 OK`):
```json
{
  "status": "pending" | "approved" | "declined" | "expired" | "cert_rotated",
  "ttlSecondsRemaining": 240,
  "bridgeStartedAt": 1735689600123,
  "verificationCode": "412593",
  "token": "<43-char base64url bearer>",
  "tokenId": "<12-hex>"
}
```

`token` and `tokenId` are populated only when `status == "approved"`. **The token is returned on every authorized poll while the request is approved** — NOT read-once. iOS may legitimately retry the same poll across a network blip, and the pollSecret bearer + cert pin gate re-reads. The token is discarded only when iOS sends `DELETE /v1/pairing/{requestId}` (acknowledgment after keychain persist) OR when TTL+grace elapses without acknowledgment, in which case the bridge revokes the minted token to prevent orphans.

`status == "cert_rotated"` indicates the bridge cert fingerprint changed between request creation and admin approve. iOS treats this as terminal and prompts the user to request again on the new cert.

**Response** (`401 Unauthorized`): missing or mismatched `pollSecret`.

**Response** (`404 Not Found`): `unknown_request` — request ID never existed, was deleted, or expired beyond its grace window. iOS treats as terminal.

### `DELETE /v1/pairing/{requestId}` (additive, since v1.2)

Cancel a pending request OR acknowledge receipt of an approved token. Same `Authorization: Bearer <pollSecret>` auth as the poll endpoint.

**Response** (`204 No Content`): success. The row is gone server-side.

**Response** (`401 Unauthorized`): missing or mismatched `pollSecret`.

The handler treats "already deleted" as success (returns 204), so a duplicate DELETE from a retrying iOS client is a no-op rather than a 404. This is the iOS-visible side of the read-many delivery contract.

### `POST /v1/pairing/redeem` (unauthenticated — additive)

Trades the one-time `code` a pairing link carries (see "Pairing URL scheme") for the device's bearer token. The link's `token` has been in a QR, a deep link or a clipboard, where anything that saw the URL saw it too. Redeeming the code gives the device a token that never travelled in a link, and ends the one that did.

**Authentication**: none. The `code` is the credential, and the TLS fingerprint the link carries is the trust anchor, as for `POST /v1/pairing/requests`: a client MUST make this request over a connection pinned to the link's `fingerprint`.

**Request body**:
```json
{ "code": "<the link's code, as the link carries it>" }
```

A code the bridge issues is the unpadded base64url encoding of 32 random bytes: exactly 43 characters, and since those carry 258 bits for 256, the last character's two low bits are zero (it is one of `AEIMQUYcgkosw048`). That is all a client may rely on about its shape, and the bridge, not the client, judges it: a client sends the code as the link carries it and reads the `400` below as a damaged link.

**Response** (`200 OK`):
```json
{ "token": "<43-char base64url bearer>", "tokenId": "<token record id>" }
```

`token` is a fresh secret for the SAME token record the link's `token` belongs to (its name, ID, last-used history and any expiry are kept, as for a rotation in the admin console), and the link's `token` stops validating in the same step. The client stores `token`, never the link's. A code is single-use and valid for 10 minutes from when the console made the QR. The console keeps one code per token, so rotating a token, which makes a fresh QR, ends the previous QR's code as well. Codes are held in memory, so a bridge restart ends every code, and the operator makes a fresh QR.

**Errors**:
- **`400 bad_request`** — the body is not `{"code": "..."}`, or the code is not shaped like one the bridge issues: exactly 43 unpadded base64url characters that decode to 32 bytes. A 43-character string whose last character carries stray low bits is refused too.
- **`410 pairing_code_invalid`** — the code is unknown, already redeemed or expired, or its token has since been revoked or has expired. One answer for all of them, so the endpoint reveals nothing about which codes exist. The client shows it (the fix is a new QR) and does NOT fall back to the link's `token`: if a copy of the link was redeemed first, that token no longer works, and a device that paired with it anyway would hold the weaker secret this exchange exists to replace.
- **`404 pairing_code_not_supported`** — a bridge that issues no codes. Such a bridge never puts `code` in a link.
- **`429 rate_limited`** with `Retry-After` — the route has a per-IP allowance of its own, which only refusals use up. Once it is used up, every refusal is this answer instead of the `400` or the `410`; a code that is good is never refused for it. (Where the bridge then can't store the new token, the answer is a `500`, and the code is used up: the fix is a new QR.)

`ProtocolVersion` stays `1`: the route and the link's `code` are additive, and a client that predates them ignores `code` and pairs with `token` as before.

### `GET /v1/search?q=<text>[&limit=<int>]` (additive, since v1.11)

Server-side library search over the FTS5 index the bridge already maintains. A client that has not finished (or does not want) a full manifest sync can still find a track.

**It serves the SERVED set.** The index is populated by triggers on the `tracks` table, so it also contains duplicate-suppressed rows — the copies `/v1/manifest` deliberately withholds. Those are joined out here, so a search result can never surface a track the manifest does not. On a bridge that advertises `wavpackApe`, a track of a format the request does not declare in `X-Bridge-Formats` is no hit either (Client formats, under `GET /v1/manifest`), and the response varies on that header.

**Query semantics.** Input is tokenised on anything that is not a Unicode letter or digit, each surviving token is quoted, and tokens of three runes or more are prefix-expanded. FTS5 operators (`AND`, `OR`, `NOT`, `NEAR`, `*`, `"`, `^`, `:`) therefore have no special meaning — a query containing them is not an error, it simply searches for the words. Ranking is BM25.

- `q` — required, **at least 2 runes** (counted in runes, not bytes, so a two-character CJK query is valid). Shorter is `400 query_too_short`.
- `limit` — optional, default `25`, clamped to `100`. A non-numeric or non-positive value is `400 bad_request`.

**Response** (`200 OK`):
```json
{
  "tracks": [
    { "path": "Aphex Twin/Selected Ambient Works/01 Xtal.flac",
      "title": "Xtal", "artist": "Aphex Twin", "album": "Selected Ambient Works" }
  ],
  "truncated": false
}
```

`path` is in the same slashless, library-relative form `/v1/manifest` emits, so it is a direct join key against a synced manifest. `title` / `artist` / `album` are `omitempty` display context, carried so a result list renders without a manifest lookup. `truncated` is a best-effort hint that more hits exist; it over-reports on an exact-limit boundary, which is the cost of not running a second count query per keystroke. `tracks` is always an array, never `null`.

**Response** (`503 Service Unavailable`): `search_unavailable` — this bridge's SQLite driver has no FTS5 module. **Terminal, not transient**: the module is compiled in or it is not, for the process lifetime. Clients should gate on the `search` feature flag rather than probing.

**Rate limit.** This is the one route a client calls per keystroke, so it draws from its own per-token bucket — `limits.search.requestsPerMinute` (default `600`) and `limits.search.burst` (default `120`). Well clear of a person typing; a stuck client is bounded. Exceeding it is the standard `429` + `Retry-After`. Operators can disable it with `limits.search.requestsPerMinute: 0`, as with the manifest and write limiters.

**Feature flag:** `search` in `/v1/health.features`, gated on the same runtime probe as the endpoint, so a bridge that advertises it can serve it.

### Music from another bridge (additive; `cloudCopyReceiverV1`)

A bridge can take music that another bridge sends it, so that a library can be copied from one to the other with no browser between them. These are the routes of the bridge that receives. The app calls none of them.

**Feature flag:** `cloudCopyReceiverV1` in `/v1/health.features`, present exactly while the bridge takes such music: its operator has turned `upload.receiver` on, which is off by default and read as the bridge starts, and it is no demo bridge. Without it every route below answers `404` `not_found`, once the token was checked.

- **Who may call.** An upload token alone (see Authentication).
- **Whose session.** An upload session belongs to the token it was made with. To every other token it is `404` `not_found`, whatever is asked of it. What a check says of a file is the same for every upload token.
- **What never happens.** Nothing that is in the library already is replaced, renamed or removed.
- **Storage that confirms later.** What a mount of remote storage says it has written may not have reached that storage yet. Where the library's folder is such a mount, its operator can have the bridge wait for a proof (`upload.receiverProofFile`). A file is `stored` there only once the storage itself was seen to hold it: a file of that path and that size, which came there after the bridge had received it. Until then it is `received`, in every commit's answer and in every check, for minutes or for hours, and in the first two minutes after the bridge has started nothing is, as long as the clocks agree. Asking does not hurry it, and nothing is to be sent again. A path whose file is gone before it was confirmed is kept for a day from when the bridge first missed it, and takes no other file meanwhile. Where the operator sets this up while sessions are open, only those whose parts lie inside the library are `404` `not_found` from the bridge's next start, and their files take a new one.
- **Paths** are relative to the bridge's first library folder, with `/` between the names, and in Unicode's composed form (NFC): 1,024 bytes at most, in 16 names of 200 bytes at most. A bridge takes audio files and what lies beside them, such as covers, booklets and lyrics. Where the storage confirms later (above), a path is 896 bytes at most, and one that the storage could never confirm is not taken either: one with U+2400 to U+241F, U+2421, U+201B or U+FFFD in it, or with a name that is nothing but one or two full-width dots (U+FF0E). Every other name is taken there as anywhere.
- **Bodies.** A check and a create take one JSON object with one member, `files`. Any other member (`root` or `overwrite`, say) is `400` `bad_request`, and so is a body on a route that takes none.
- **Time.** A commit has no time limit, and a chunk none while its bytes keep coming. Every other route answers within 15 minutes; where the operator has set a limit for the library, the bridge counts the library before it says how much it can take.

What the bridge says of a file is one of these states. A sender reads a state it does not know as "not copied".

| State      | Said by       | What it means |
|------------|---------------|---------------|
| `stored`   | check, commit | The bridge received these bytes or read them itself, and `sha256` is their digest. The file was written through to its disk, and so was every folder from its own up to the library's. Where the system has no way to do that for a folder (Windows), the file alone was. On a library whose storage confirms later (above), that storage was seen to hold the file. |
| `received` | check, commit | As `stored`, but a folder could not be written through yet, or the bridge could not write down that it was; `reason` says which. The bridge tries again as it starts, every ten minutes, and whenever the file is asked about. Or the library's storage has not confirmed the file yet (above). |
| `present`  | check         | A file of that size is there, and the bridge has no record of receiving it as it is now, or could not write it through to its disk. It says nothing of the file's bytes. |
| `absent`   | check         | Nothing is there. |
| `conflict` | check         | Something else is there: a file of another size, a folder or a link, or a file or a link where one of the path's folders would be. Or the path is kept for a file that is gone again and that the storage has not confirmed yet (above). `reason` says what. |
| `refused`  | check         | The bridge would not take the file, for its name, its size or its place: a name longer than the library's storage takes, say, one that this storage could never confirm (Paths, above), or a folder that is on another disk than the library's, where the bridge can tell; where it cannot, the commit answers `failed`. `reason` says why. |
| `exists`   | commit        | Something is there, and stays as it is: what was there before, what another program put there meanwhile, or the file itself where the disk did not take it in its place. On a library whose storage confirms later (above), the path can also be kept, with nothing there: for a file that is gone again and not confirmed yet, or for one that another session has begun to place. `reason` says which. Nothing is said of its bytes. |
| `failed`   | commit        | The bridge cannot say that it has the file. `reason` says why. While its session lasts, the next commit tries the file again, which may have to be sent again first. |

**`stored` is the one state that says a file is copied, and it says so of the bytes whose `sha256` it names**, in a check as in a commit's answer; `received` speaks of those bytes too. A file that was changed at the sending bridge can have kept its size, so a sender takes its own file for copied only where `sha256` is the digest of that file as it is now.

`stored` is about the moment it was said. The bridge knows a file by its size and its modification time, so it does not see a program that changes a file and puts both back.

**`GET /v1/uploads/capacity`** says how much the bridge can take now:

```json
{ "availableBytes": 412316860416, "maxFileBytes": 8589934592, "maxSessionFiles": 2000, "chunkBytes": 4194304 }
```

`availableBytes` is the most a session could declare now, with what the bridge keeps free and what it needs to prepare the files taken off, and never below 0. It is left out where the bridge cannot tell, which means neither 0 nor enough. `maxFileBytes` is the largest file it takes, `maxSessionFiles` the most files of one session, and `chunkBytes` how much to send at a time. `backlogBytes` is there on a bridge whose storage confirms later (above) alone: how many bytes of what it received wait for that, 0 where none do.

**When too much waits.** Such a bridge lets only so much wait at a time, 20 GiB unless its operator has set another limit. At the limit a create and a commit answer `429` `backlog_full` with `Retry-After`. Nothing has failed: a session stays with what it holds, and the sender asks again later. A chunk is taken all the same. A commit that comes to the limit on its way answers `200`, with `failed` for the files it did not come to. The next commit takes them, or answers with that `429`. A commit also places no other file after one that came into the library while the bridge could not write that down. That file is `failed` too, though it counts among what waits, and the next commit writes down what is missing and goes on.

**`POST /v1/uploads/check`** asks what is there at each path, 1 to 1,000 of them in a body of at most 8 MiB:

```json
{ "files": [ { "path": "Artist/Album/01 Song.flac", "size": 31457280 },
             { "path": "Artist/Album/cover.jpg", "size": 204800 } ] }
```

The answer has one entry for each file, in the same order. `sha256` comes with `stored` and `received` alone:

```json
{ "files": [ { "path": "Artist/Album/01 Song.flac", "state": "stored",
               "sha256": "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08" },
             { "path": "Artist/Album/cover.jpg", "state": "absent" } ] }
```

It answers about the paths it was asked about, and names no other place where the same song lies. A name the bridge would not take does not fail the others. A library that is not there, or cannot be read, is an error for the whole request, never `absent`. A single folder that the bridge may not read is enough for that, where a path leads into it (`503` `library_unreadable`). The answer does not say which folder it is, so a sender asks again in smaller parts.

**`POST /v1/uploads/sessions`** makes a session for the files to send, and answers `201`. The body is as a check's, of at most `maxSessionFiles` files. A file may also carry `digest`, the SHA-256 of the whole file in hex, which the bridge compares once it has the last byte; and `modified` (milliseconds since 1970) and `fingerprint` (128 hex digits), which it keeps and gives back for the sender's own use.

```json
{ "id": "f0c1…", "createdAt": "2026-12-30T10:15:00Z", "chunkBytes": 4194304,
  "files": [ { "id": "8c2e…", "path": "Artist/Album/01 Song.flac", "size": 31457280, "offset": 0, "complete": false } ],
  "rejected": [ { "path": "Artist/Album/notes.exe", "reason": "\".exe\" is not an accepted file type" } ] }
```

A file the bridge does not take, one a check answers with `refused` among them, is in `rejected` with the reason, which no later answer repeats, and the others are taken; where it takes none, the answer is `400` `invalid_request`. A folder that the bridge may not read refuses the whole create, as it does a check; a commit fails the files in it alone. A commit also fails, each time, a file with a path that the storage could never confirm (Paths, above), and places nothing for it: only a session from before its operator had the bridge wait for that storage can hold one. A session needs room for all of its files (`507` `insufficient_storage`). It is refused with `409` `no_replace_unsupported` where the library's storage has no way to add a file without the risk of replacing one, so that nobody sends for hours first, and with `409` `storage_not_durable` where the library's storage, or the one the files are prepared on, does not say that it keeps what is written to it. A session that took no chunk for a day is removed with what it holds, and so is one that was made seven days ago; the operator can set another time than the day, and one longer than seven days holds for both.

**`GET /v1/uploads/sessions`** lists the sessions of the token, as an array of the shape above. One that has ended is not among them.

**`GET /v1/uploads/sessions/{sid}`** answers one session. A file's `offset` is how much of it the bridge has on its disk, and where the next chunk begins. A complete file carries `sha256`, the digest of what was received.

**`PUT /v1/uploads/sessions/{sid}/files/{fid}?offset=<N>`** sends the bytes of a file from `offset` on, as they are, with `Content-Digest: sha-256=:<base64>:` (RFC 9530) of this chunk, which is required.

```json
{ "offset": 8388608, "size": 31457280, "complete": false }
```

The answer's `offset` is where the next chunk begins; a complete file carries `sha256`. A chunk at another offset than the bridge's is `409` `offset_mismatch`, whose `offset` is the bridge's, and one whose bytes are not those of its digest is `400` `digest_mismatch`. So is the chunk that completes a file where the whole file is not the one its `digest` names. That chunk is refused as often as it is sent: the file takes a new session, and the others of this one can be committed all the same. A chunk with more bytes than its file has left is `413` `too_large` where a `Content-Length` says so, and `digest_mismatch` where there is none. One that the bridge's disk does not take is `507` `insufficient_storage` where the disk is full, and `500` `internal` where it fails. Each of them leaves the file as it was. A body that breaks off is `400` `body_incomplete`, and one that brings nothing for 30 seconds can be. After that, or after an answer that did not come, the session says where to go on.

**`POST /v1/uploads/sessions/{sid}/commit`** brings the session's files into the library. It takes no body. It answers `200` with every file of the session, in the session's order, also where some failed:

```json
{ "files": [ { "path": "Artist/Album/01 Song.flac", "state": "stored",
               "sha256": "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08", "size": 31457280 } ] }
```

A commit may copy and read for many minutes. It goes on when its sender goes away, and a second one meanwhile is `409` `commit_in_flight`. The session ends with the commit in which no file failed. From then on it is in no list, and every request for it but its commit is `404` `not_found`. For seven days that commit answers its files again, each with its state as it is then: one that is gone from the library since is `failed`, and one that another file has taken the place of is `exists`. After that it is `404` `not_found` as well. An error for the whole commit, such as no room under the operator's limit for the library, or a library that is not there, ends nothing: the session is still there to be committed again.

**`DELETE /v1/uploads/sessions/{sid}`** gives a session up, with what the bridge holds of its files, and answers `204`. What a commit has brought into the library stays there. While the session commits it is `409` `commit_in_flight`.

**In what order.** A sender checks its files, makes a session for those that are `absent`, sends each one from its `offset` to its end, and commits. An empty file needs no chunk, and is not `complete` before the commit. Where the commit answers `failed` for a file, the sender reads the session, sends what is not `complete` from its `offset`, since the bridge can have lost what it held of the file, and commits again. Where a file that is `complete` is answered `failed` again, sending it once more changes nothing: the sender stops with that file, shows its `reason`, and gives the session up with `DELETE` once the others have their answers. On a bridge that names `backlogBytes` such a `failed` can be the limit's, so there the sender goes on committing for as long as each commit brings in another file. A file with any other answer is not sent again, whatever the session says of it. A session that is `404` can have ended with an answer that never came, so its commit is asked again; a file that the commit of an ended session answers with `failed` takes a new session. And a file that is `present` can be the sender's own, which only sending it tells: once the session has the whole file, the commit compares the two, and answers `stored` where their bytes are the same and `exists` where they are not. On a library whose storage confirms later (above) it compares nothing, and answers `exists`; and so it does once the operator has taken that setting out again, for as long as a file there may still wait.

### Shared listening state v1 (reserved, not served)

Shared listening state v1 links a home bridge with a hosted one, so that an owner can share favorites, playlists and listening history between them, category by category, and makes every device that writes a bridge's ordinary backups qualify as a sender first. **Nothing in this section is served yet**: no route below is registered (a `/v1` route answers net/http's plain-text `404`, an `/api/linked/` route the console's catch-all `404`), `/v1/health` advertises none of its keys in either view, and no answer carries anything it adds. The optional `historyEventId` of `GET /v1/history`'s events is the ordinary feed's own field (Playback history, above), not a part of this contract served early. `ProtocolVersion` stays `1`. Its names and shapes are declared in `internal/api/statewire`, which only tests import, and its goldens are in `internal/api/statewire/testdata`.

**Capability keys.** Three keys of `/v1/health.features`, each a gate of its own: none implies another, pairing grants no sharing, and every key health advertises today keeps its meaning.

| Key | Advertised only while |
|---|---|
| `historyEventIds` | the bridge takes the identified history upload |
| `rendererHistory` | the bridge's own player records what it plays as history; it says nothing of sharing, and, reserved with this section, it is not advertised for the player's local history (Playback history, above) |
| `stateLinkV1` | a link is configured on this bridge and complete |

**Authorities.** Each route is held to one authority:

| Authority | Who holds it |
|---|---|
| `ordinary` | a paired bearer on a device its `X-Device-Token` attributes, as a device's backups are written today |
| `state` | a link's home bridge, at the hosted bridge its tenant is assigned to, by a grant bound to the home bridge's key |
| `linked` | a paired bearer on a device bound to it, on either bridge of a link, the device enrolled by the owner for the link and for each category it reads or writes |
| `console` | the home bridge's console alone: a request on the socket positively marked as its loopback listener (a request that carries no mark reads as loopback today, which is no such mark), loopback mode at the bridge's start and now, a local peer, a loopback `Host`, the same origin, and the console's CSRF check at the request's entry and again at its commit; never the home-network socket, a proxy, public mode or a hosted bridge |

An erasure of a link's state takes an authority of the owner's own, apart from these four. A link is made outside the bridge, on the owner's account, in two approvals of the owner's, its preview (`POST /v1/me/tenant/state-links/prepare`) and the link itself (`POST /v1/me/tenant/state-links`): this contract depends on both and defines neither. A link activates only once every writer of each category it enrolls is a qualified sender and the preview the owner approved still agrees with what the bridge counts (`Inventory`, at the same `linkGeneration`).

**Routes.** Linked state has eight reads and one write, its operations, each under three prefixes with the same shapes: `/v1/state/` for the `state` authority, `/v1/linked/` for `linked` and `/api/linked/` for `console`.

| Resource | `state` | `linked` | `console` | Body | Answers |
|---|---|---|---|---|---|
| Membership | `GET /v1/state/membership` | `GET /v1/linked/membership` | `GET /api/linked/membership` | none | `200` `Membership` |
| Inventory | `GET /v1/state/inventory` | `GET /v1/linked/inventory` | `GET /api/linked/inventory` | none | `200` `Inventory` |
| Changes | `GET /v1/state/changes?cursor=` | `GET /v1/linked/changes?cursor=` | `GET /api/linked/changes?cursor=` | none | `200` `ChangesPage`; `410` `state_reset` |
| History | `GET /v1/state/history?cursor=` | `GET /v1/linked/history?cursor=` | `GET /api/linked/history?cursor=` | none | `200` `HistoryPage`; `410` `state_reset` |
| Favorites | `GET /v1/state/favorites` | `GET /v1/linked/favorites` | `GET /api/linked/favorites` | none | `200` `Favorites` |
| Playlists | `GET /v1/state/playlists` | `GET /v1/linked/playlists` | `GET /api/linked/playlists` | none | `200` `Playlists` |
| A playlist | `GET /v1/state/playlists/{id}` | `GET /v1/linked/playlists/{id}` | `GET /api/linked/playlists/{id}` | none | `200` `Playlist` |
| Mappings | `GET /v1/state/mappings` | `GET /v1/linked/mappings` | `GET /api/linked/mappings` | none | `200` `Mappings` |
| Operations | `POST /v1/state/operations` | `POST /v1/linked/operations` | `POST /api/linked/operations` | `Operation` | `202` `Receipt` pending, `200` `Receipt` committed; `409` `stale` with `Stale`; `409` `operation_id_conflict`; `410` `state_reset`; `400` `bad_request` |

| Route | Authority | Headers | Body | Answers |
|---|---|---|---|---|
| `POST /v1/state/history/batch` | `state` | none | `StateHistoryBatch` | `202` `BatchAnswer`; `410` `state_reset` |
| `GET /v1/backup/sender?cursor=` | `ordinary` | `X-Client-Version` | none | `200` `SenderStatus`; `403` `forbidden` |
| `POST /v1/backup/sender` | `ordinary` | `X-Client-Version` | `SenderChoice` | `200` `SenderChoice`; `403` `backup_routing_stale`; `400` `bad_request` |
| `POST /v1/history/identified-batch` | `ordinary` | `X-Backup-Routing-Generation` | `IdentifiedBatch` | `202` `BatchAnswer`; `413` `request_too_large`; `400` `bad_request`; `403` `backup_routing_stale` |

Beside its own answers, each `/v1` route above refuses as `/v1` does today: `401` `unauthorized` without a valid bearer where its authority takes one, `403` `forbidden` where the caller does not hold the route's authority, `400` `device_token_required` where an `ordinary` route has no valid `X-Device-Token`, and `400` `bad_request` for a body or a query it does not take. A `cursor` is opaque: a client sends a page's `nextCursor` back as it came. In linked state, a changes page lists entries in rising `sequence` up to a high-water published before the read and fixed for it (`highWater`), a reset alone on its page; a history page lists events by falling `sequence`, an event whose recording has no copy on this bridge included. A linked cursor is bound to the member, the scope, the generation, the high-water and the last sequence it read; every page is reauthorized, and `exhausted` says the read has reached its high-water. No linked read shows a change before the heads the two bridges hold durable agree on it. A linked cursor, a batch or an operation made at a generation the link no longer has is `410` `state_reset`: the client rereads the membership and starts over. A sender's own page of dispositions pages by rules of its own (Dispositions, below).

**Sender qualification.** Once it ships, a bearer writes an ordinary backup only as a qualified sender. A bearer is `pending` from its pairing, a rotation or a replacement until the bridge accepts its first choices, and `qualified` after. A pending bearer may use `GET /v1/health` and the two sender routes alone: anything else it asks is `403` `sender_qualification_required`, refused before the route runs, the pairing routes, which take no bearer, aside. Both sender routes, served before, during and after a link, take a bearer, a device its `X-Device-Token` attributes and exactly one valid `X-Client-Version` at or above the bridge's floor, compared by its numeric components from the left; a version alone never qualifies a sender, and the floor is a value the bridge names, set once a release of the app that qualifies ships (none is set yet). The choices are `favorites` (the one favorites document, its tracks and its albums), `playlists` and `history` (both ordinary history uploads), apart from a link's categories (`scope`) though spelled alike. `GET /v1/backup/sender` answers the bearer's `status`, the ordinary backups this bridge supports (`supported`), the `routingGeneration` a choice is made against and `choices`, the whole set the bridge accepted for this bearer on this device, only while that set is bound at that generation: `choices` is absent where none is, a pending bearer's included, and never shows a set bound at an earlier generation as current. `POST /v1/backup/sender` sends that generation as read and an explicit `true` or `false` for every supported choice: one omitted, unknown or unsupported is `400` `bad_request`, and every choice `false` qualifies as any other does. The choices are bound to that bearer, its device and the generation. A bearer's first choices and a change of them advance the generation; its unchanged choices sent at the current generation, whether a writer reconfirms them or resends them, are bound there without advancing it and answer the choices accepted and the generation; a submission at any other generation, a delayed older one included, is `403` `backup_routing_stale` and changes nothing. A change of routing asks every writer to reconfirm its choices, expired and offline writers included: until it sends them at the new generation, a writer stays `qualified`, its status carries no `choices`, and none of its protected writes is admitted, whatever its header. A status `qualified` without `choices` tells a writer neither the set last accepted for it nor that it may write. A client whose submission is refused `403` `backup_routing_stale` discards it, never sending it again with another generation, and changes or reconfirms its choices only with the user's fresh consent against the generation it read; neither a read, a delayed answer, a choice the client remembers nor a generation it newly sees is consent, so a withdrawn choice is never restored by sending it at another generation. A writer reconfirms its choices without asking the user only where it knows the set the bridge accepted for it last, with no later submission of its own unanswered or refused; one that cannot know which set the bridge accepted last keeps its work and its unresolved choice, suspends every automatic protected write and every automatic submission to change or reconfirm its choices, shows the user the destination, what it has already shared there and its choices, and submits a set only with the user's fresh explicit consent against the generation it read, recovering by the same rules if routing moves again. Before protection begins (Protected writes, below), every writer the bridge keeps a token for, offline writers included, either qualifies or is revoked explicitly with its removal verified, keeping its ordinary service until that transition; a writer whose expiry bars it from qualifying is revoked and paired anew, since an operator's edit of a token's expiry that would give it back its access needs its current bearer qualified (Operator: Token lifecycle, below).

**Protected writes.** Once sender qualification ships, these ordinary writes need one `X-Backup-Routing-Generation` beside their own checks, the identified upload from its start:

| Protected write | Authority | Headers |
|---|---|---|
| `PUT /v1/playlists/{id}` | `ordinary` | `X-Backup-Routing-Generation` |
| `DELETE /v1/playlists/{id}` | `ordinary` | `X-Backup-Routing-Generation` |
| `PUT /v1/favorites` | `ordinary` | `X-Backup-Routing-Generation` |
| `POST /v1/history/batch` | `ordinary` | `X-Backup-Routing-Generation` |
| `POST /v1/history/identified-batch` | `ordinary` | `X-Backup-Routing-Generation` |

The header is sent once, its value the current routing generation in decimal, the same on every resend of the write. The bridge checks the generation, the bearer, its device and its choices at the write's admission and again at its commit: a header missing, malformed, repeated or not current is `403` `backup_routing_stale`, and the write has no effect. The client never sends a write refused so again with its header replaced or its capture stamps changed: it keeps the work it meant to write, reruns its qualification by the rules above, reconciles the work's eligibility and the user's consent, and makes a new write of the work at the current generation only where the choices bound there enable it and the work is still eligible. A refused write gives no leave to settle an unanswered or refused submission of choices without the user, and a withdrawal that was refused holds every automatic submission and upload until the user consents afresh, even where the client knows the set the bridge accepted last; consent then given to the withdrawn choice enables only work of that choice captured after the consent, and work whose choice was withdrawn, or that is no longer eligible, is never sent. Once the bridge learns that a link was undone it moves the routing generation to a value it has never used, and the protection the link set stays. Each write keeps its own validators and answers, `DELETE /v1/playlists/{id}` its `404` `not_found`.

**Identified history upload.** `POST /v1/history/identified-batch` takes the ordinary upload's events (`POST /v1/history/batch`, above), each with a `historyEventId`, a random lowercase UUID its app gives it once, the `sourceIncarnation` of the store that recorded it and the `producerBinding` that recorded it, each a lowercase UUID. The 4 MiB byte cap takes priority, then the 200-event count on a syntactically valid `events` array, then request shape (malformed JSON, a body that is not one JSON object with one `events` array, missing, null or repeated `events`, trailing values, or malformed `sourceIncarnation` or `producerBinding`): past 200 events or 4 MiB is `413` `request_too_large`, and a shape failure `400` `bad_request`; neither writes anything. On a platform without a directory barrier or a store whose file system keeps no locks, the bridge refuses before writing anything with `500` `internal` and no acknowledgement, while `POST /v1/history/batch` and `GET /v1/history` keep working; any other `500` `internal` error after a write may still have stored the events, and an identical resend is safe and answers the stored outcome. Otherwise each event has its own outcome, the first that applies, in `results`, indexed from zero in the batch's order and carrying the event's `historyEventId` but where that ID is what was refused:

| Outcome | When |
|---|---|
| `invalid_id` | `historyEventId` is not a lowercase UUID |
| `invalid_path` | `path` is empty once read as the ordinary upload reads one: trimmed, `\` read as `/`, a leading `/` dropped |
| `invalid_start` | `startedAt` is not after the Unix epoch |
| `invalid_duration` | `durationUsed` is not above zero as decoded: zero, or a positive value so small it decodes as zero; a positive fraction is kept |
| `id_conflict` | its ID was sent before, keyed by `(sourceIncarnation, historyEventId)` with independent sources, with an event that differs across all normalized fields including `producerBinding`, device attribution, path, `startedAt`, exact `durationUsed`, codec, variant and output target; an identical resend answers the outcome it had, which the bridge keeps, and ordinary history pruning keeps retry evidence so a pruned event's identical resend answers its original outcome without reinserting it and a changed resend still answers `id_conflict` |
| `ordinary_only` | kept in the ordinary history alone, with its `reason`: `not_shared`, its category is not shared, or `sharing_generation_mismatch`, it was shared under a generation that is not the link's |
| `queued` | queued for sharing |

A client that has sent an event here never sends it through `POST /v1/history/batch` as well, whatever it was answered. Shared history holds one event for each link and `historyEventId`, past a receipt's 90 days too, and refuses one resent with other bytes. An ordinary event's device attribution stays on the bridge that recorded it. `GET /v1/history`'s events carry the optional `historyEventId` when one is recorded in the store, while `POST /v1/history/identified-batch` stays reserved (404) and the bridge's own player records an event only where the operator opts in to its local history (`output.player.localHistory`, off by default), an opt-in inactive in this release.

**Dispositions.** What becomes of a `queued` event reaches the sender that sent it, keyed by its `historyEventId` and ordered by when its disposition changed, so a later change to an old event comes after the cursor the sender holds: `pending` until the hosted bridge has published it, then `published`, or `ordinary_only` with its `reason` once a sharing generation definitively does not match, at the source, at a refresh or at the authority, on the sender's next authorized read, even once its delivery has cleared. The sender reads them on its own status read, before, during and after a link, its enrollment lost included, where the `cursor` query is optional: with no query `GET /v1/backup/sender` is the qualification read and carries no page; `?cursor=` with no value answers the sender's first page of dispositions (`dispositions`), and with a page's `nextCursor` as the value, the page after it, a convention of this read alone. The query's form is checked before any cursor is looked up: a query that is not absent, `cursor=` with no value or `cursor=` with one value and no `&` (a bare `cursor` without `=`, another parameter or a second `cursor`, for instance) is `400` `bad_request`, refused before a cursor issued to another sender could be `403` `forbidden`. A sender's page holds the dispositions of the events its bearer sent from its device, nothing of another sender's, each entry of kind `disposition` or `reset`, in rising `sequence` of the sender's own up to a `highWater` fixed for the read, through a loss of enrollment and a change of generation while its ordinary authority holds; once a read is `exhausted`, its `nextCursor` reads on past that high-water, so a later change to an older event is read too, and a read with nothing new answers `200` with `changes` `[]`, `exhausted` `true`, the high-water and a usable `nextCursor`. Each disposition and each cursor is bound to the bearer and the device that sent the event, at the member that holds it, and every page is reauthorized: a pending, rotated or replacement bearer, another bearer on the same device or the same bearer on another device reads no other sender's entries, a cursor issued to another sender is `403` `forbidden`, and neither a cursor nor an event's ID confers authority. An enrolled device also reads them as entries of kind `disposition` in `GET /v1/linked/changes?cursor=`, under that feed's enrollment, publication and cursor rules; either read shows `published` only once the event is published, and a sender never needs linked access, a new upload or a reread of its ordinary history to learn its event's outcome. The event kept in the ordinary history stays as it is whatever its disposition. An erasure of the link's state is one entry of kind `reset`, its `sequence` and kind alone, alone on its page, on either read, and no later read returns an entry it erased. How long a disposition is kept, and how many entries a page holds, are left to a later version of this contract.

**Linked data.** A membership names the link, the member answering and its `role`, the caller's `authority`, the link's `epoch`, the tenant's incarnation and the link's generations: its own, its history's, its mappings' and its senders' routing, each moved by the bridge alone. Each category of a membership has a generation of its own, which moves when the owner activates, pauses or resumes it, and its `consentedAt` is stamped when it is first activated and never moves again; clearing the history moves the history generation. A read of the playlists answers a strong `ETag`, `"<categoryGeneration>.<revision>"`, and a read of one playlist `"<categoryGeneration>.<contentRevision>.<lifecycleRevision>"`, each number in decimal, `categoryGeneration` the playlists category's generation. A recording is named by its `recordingKey`, never by a path, and maps to as many copies on this bridge as it has: `missing` for none, `confirmed` for one and `multiple` for more. A mapping carries its `version` and the list its `mappingGeneration`; the bridge keeps the keys and the evidence an operation's origin sent, an alias (`aliasOf`, another recording of the list), the owner's `override`, a slot whose recording has no copy, in its place, and the `metadata` the owner approved. No shape of linked state carries a path, a fingerprint, hardware, a device's identity, a credential or text derived from a path, not even hashed: a mapping's `metadata` is text a person reads.

**Operations.** A write of linked state is an `Operation`: a random `operationId` its origin keeps durably, the `origin`, the `linkGeneration`, `categoryGeneration` and `epoch` it was made at, its `scope`, and its `intent`, the unpadded base64url of one `Intent` object (its action, the keys it acts on as its origin named them, and the evidence its origin observed), encoded once by the origin and sent as the same bytes on every resend; its `bases` and `candidates` stay outside it, so a resend can refresh them. `categoryGeneration` is the generation the category its `scope` names had when the action was made, fixed then and the same on every resend; it is never taken from a later membership, a revision, the link's generation or a refreshed base. Once the caller is authorized, the bridge checks the `operationId` within the link's generation before it resolves an alias, compares a revision or compares a category's generation, in this order. Other intent bytes under an `operationId` the bridge has bound are `409` `operation_id_conflict` and change nothing, even where they decode to an equivalent intent. The same intent bytes under one whose committed receipt the bridge keeps are answered with that original `200` receipt, its revision and `sequence` unchanged whatever `categoryGeneration` they carry, once the commit's publication is verified; under one still pending at the category generation that admitted it, `202` pending, neither applied nor bound again. Work pending since a category generation that is gone is reconciled by its `operationId` with the authority first, whatever generation the resend carries: a commit stands and is answered as above, nothing is disclosed, reset or committed again while its outcome or its publication is uncertain, and only work shown never committed is `410` `state_reset`, which ends its pending path. A `409` `stale` binds the `operationId` to its intent bytes and its `categoryGeneration` without a receipt. A resend of those bytes where the generation bound or the one it carries is not its category's generation now, like an `operationId` not seen before whose `categoryGeneration` is not, is `410` `state_reset`, before an alias is resolved or a revision compared: the binding stays as it was, an unseen `operationId` stays unbound, and nothing is written, no receipt, document, changes feed entry or outbox entry; otherwise the ordinary alias, revision and operation rules decide it. A resend whose envelope differs, its `categoryGeneration` included, never binds the `operationId` again, makes pending work current or makes a stale action new. An `operationId` whose committed receipt is past the days it is answered again is neither unseen nor bound by a `stale`, and a resend never applies it again: its origin adopts a fresh baseline and reconciles it by `operationId`, reviewing what is uncertain before it sends anything again. On `410` `state_reset` the client stops writing that category, rereads the membership, fetches a fresh baseline and reconciles its unfinished work by `operationId`, reviewing what is uncertain before it submits anything new and never restamping an old action. The bridge requires the caller's authorization and a matching link generation, `epoch`, `scope` and category generation from an operation's admission to its commit. A receipt is `pending`, or `committed` at a revision and a `sequence` of the changes feed, and never goes back from `committed`; publication decides only when a commit is disclosed, and adds no state or field to a receipt. On `409` `stale` the client merges the document the answer carries and resends once, with its bases refreshed and the same `operationId`, `categoryGeneration` and intent bytes; stale again, it keeps the operation pending.

**Limits.** What one request, page or document may hold, and how long a receipt is kept:

| Limit | Value |
|---|---|
| Events in an identified batch | 200 |
| Bytes of an identified batch | 4 MiB |
| Events in a state history batch or page | 200 |
| Entries in a changes page | 250 |
| Bytes of a state history batch or page, or of a changes page | 512 KiB |
| Bytes of a document | 16 MiB |
| Days a committed receipt is answered again | 90 |

**Shapes.** Each shape's keys with their types, in two columns by presence: the keys always present and the optional ones, each column in the order the bridge writes its keys. The table does not say how the two columns interleave: `EventResult` writes its optional `historyEventId` between `index` and `outcome`. A key always present is sent even when it is `0`, `false` or empty, a list as `[]`, never `null`; an optional key is absent when it has no value, never `null` or `""`, and an optional number or boolean that is present may be `0` or `false`, but in `OutputTarget`, whose members are the ordinary upload's, and `AlbumKey`'s `year`, where `0` is none. `integer` is a JSON integer of up to 64 bits, which a client, a browser included, reads as a 64-bit integer and never through a floating-point number: a generation, a revision or a sequence may pass 2^53. `number` is a JSON number, `uuid` a lowercase UUID of 36 characters, `epoch` 32 lowercase hexadecimal characters, `cursor` opaque, `base64url` unpadded base64url, `[T]` a list of `T`, and a capitalised type the shape of that name. Times are UnixNano integers.

| Shape | Always present | Optional |
|---|---|---|
| `SenderStatus` | `status` string, `supported` [string], `routingGeneration` integer | `choices` SenderChoices, `dispositions` DispositionPage |
| `SenderChoices` |  | `favorites` boolean, `playlists` boolean, `history` boolean |
| `SenderChoice` | `routingGeneration` integer, `choices` SenderChoices |  |
| `DispositionChange` | `sequence` integer, `kind` string | `historyEventId` uuid, `disposition` string, `reason` string |
| `DispositionPage` | `changes` [DispositionChange], `highWater` integer, `nextCursor` cursor, `exhausted` boolean |  |
| `OutputTarget` |  | `interfaceType` string, `deviceName` string, `outputRate` integer, `isDoP` boolean |
| `IdentifiedEvent` | `historyEventId` uuid, `sourceIncarnation` uuid, `producerBinding` uuid, `path` string, `startedAt` integer, `durationUsed` number | `codec` string, `variantId` string, `outputTarget` OutputTarget |
| `IdentifiedBatch` | `events` [IdentifiedEvent] |  |
| `EventResult` | `index` integer, `outcome` string | `historyEventId` uuid, `reason` string |
| `BatchAnswer` | `accepted` integer, `dropped` integer, `results` [EventResult] |  |
| `SharedEvent` | `historyEventId` uuid, `recordingKey` uuid, `startedAt` integer, `durationUsed` number | `sequence` integer |
| `StateHistoryBatch` | `epoch` epoch, `linkGeneration` integer, `categoryGeneration` integer, `historyGeneration` integer, `events` [SharedEvent] |  |
| `HistoryPage` | `events` [SharedEvent], `highWater` integer, `exhausted` boolean | `nextCursor` cursor |
| `Generations` | `link` integer, `history` integer, `mapping` integer, `routing` integer |  |
| `Enrollment` | `scope` string, `state` string, `generation` integer, `enrolled` boolean | `consentedAt` integer |
| `Membership` | `linkId` uuid, `memberId` uuid, `role` string, `authority` string, `epoch` epoch, `tenantIncarnation` uuid, `generations` Generations, `categories` [Enrollment] |  |
| `Range` | `from` integer, `to` integer |  |
| `CategoryCount` | `scope` string, `count` integer, `bytes` integer, `conflicts` integer | `range` Range |
| `Inventory` | `linkGeneration` integer, `categories` [CategoryCount] |  |
| `Metadata` | `title` string, `artist` string | `album` string |
| `Mapping` | `recordingKey` uuid, `version` integer, `state` string, `copies` integer, `override` boolean | `aliasOf` uuid, `metadata` Metadata |
| `Mappings` | `mappingGeneration` integer, `mappings` [Mapping] |  |
| `AlbumKey` | `album` string | `albumArtist` string, `year` integer |
| `FavoriteTrack` | `recordingKey` uuid, `favoritedAt` integer |  |
| `FavoriteAlbum` | `album` string, `favoritedAt` integer | `albumArtist` string, `year` integer |
| `Removal` | `removedAt` integer, `operation` uuid | `removalRevision` integer |
| `TrackRemoval` | `recordingKey` uuid, `removedAt` integer, `operation` uuid | `removalRevision` integer |
| `AlbumRemoval` | `album` string, `removedAt` integer, `operation` uuid | `albumArtist` string, `year` integer, `removalRevision` integer |
| `Favorites` | `revision` integer, `tracks` [FavoriteTrack], `albums` [FavoriteAlbum], `tombstones` [TrackRemoval], `albumTombstones` [AlbumRemoval] |  |
| `PlaylistSummary` | `id` uuid, `name` string, `contentRevision` integer, `lifecycleRevision` integer |  |
| `Slot` | `slotId` uuid, `recordingKey` uuid |  |
| `Playlist` | `id` uuid, `name` string, `contentRevision` integer, `lifecycleRevision` integer, `slots` [Slot], `deleted` boolean | `conflictOf` uuid |
| `Playlists` | `revision` integer, `playlists` [PlaylistSummary], `deletedIds` [uuid] |  |
| `Bases` |  | `baseRevision` integer, `baseContentRevision` integer, `baseLifecycleRevision` integer |
| `Candidates` | `slots` [Slot] |  |
| `Operation` | `operationId` uuid, `origin` uuid, `linkGeneration` integer, `categoryGeneration` integer, `epoch` epoch, `scope` string, `intent` base64url, `bases` Bases | `candidates` Candidates |
| `IntentKeys` |  | `recordingKey` uuid, `album` AlbumKey, `playlistId` uuid, `name` string, `slots` [Slot] |
| `Evidence` | `revision` integer, `actedAt` integer | `dependsOn` [uuid] |
| `Intent` | `action` string, `keys` IntentKeys, `evidence` Evidence |  |
| `Receipt` | `operationId` uuid, `state` string | `revision` integer, `sequence` integer |
| `Stale` | `error` string, `message` string, `server` Favorites or Playlist |  |
| `Change` | `sequence` integer, `kind` string | `key` uuid, `operation` uuid, `origin` uuid, `revision` integer, `historyEventId` uuid, `disposition` string, `reason` string |
| `ChangesPage` | `changes` [Change], `highWater` integer, `nextCursor` cursor, `exhausted` boolean |  |

**Words.** Each string key below takes only these words:

| Key | Words |
|---|---|
| `SenderStatus.status` | `pending`, `qualified` |
| `SenderStatus.supported` and the keys of `SenderChoices` | `favorites`, `playlists`, `history` |
| `scope` | `favorites`, `playlists`, `history` |
| `Membership.role` | `home`, `hosted` |
| `Membership.authority` | `state`, `linked`, `console` |
| `Enrollment.state` | `pending`, `active`, `paused` |
| `Mapping.state` | `missing`, `confirmed`, `multiple` |
| `EventResult.reason`, `Change.reason` and `DispositionChange.reason` | `not_shared`, `sharing_generation_mismatch` |
| `Intent.action` | `favorite`, `unfavorite`, `create_playlist`, `rename_playlist`, `edit_playlist`, `delete_playlist`, `restore_playlist` |
| `Receipt.state` | `pending`, `committed` |
| `Change.kind` | `favorites`, `playlist`, `mapping`, `disposition`, `reset` |
| `DispositionChange.kind` | `disposition`, `reset` |
| `Change.disposition` and `DispositionChange.disposition` | `pending`, `published`, `ordinary_only` |

The hosted bridge's confirmation that it has published a link's changes is internal, between the two bridges, with no route here: its contract is the types and goldens of `internal/api/statewire`.

## Error responses

Errors are JSON, with the exceptions listed under the table:
```json
{ "error": "short-code", "message": "human-readable detail" }
```

| Status | `error` code             | When                                              |
|-------:|--------------------------|---------------------------------------------------|
|    202 | `pending`                | Artwork / artist-image enrichment not yet cached, an artist-image portrait lookup the bridge will still make (both enrichment switches on), or a booklet the bridge knows but has not downloaded yet (`GET /v1/booklet/{mbid}`); carries `Retry-After` |
|    400 | `bad_request`            | Malformed path, query parameter or request body, or a path that names no library root; `PUT /v1/outputs/{id}/dsd`: a body, or a mode, cap or DAC token, the route does not take; `POST /v1/media-url`: a body that is not one JSON object of at most 4 KiB holding a string `path`, an optional `variant` and nothing else; under `/v1/uploads`: a body, an `offset` or a `Content-Digest` the route does not take |
|    400 | `range_required`         | `/v1/read` called without a `Range` header        |
|    400 | `query_too_short`        | `GET /v1/search` with `q` shorter than 2 runes    |
|    400 | `device_token_required`  | `/v1/playlists`, `/v1/favorites` or `POST /v1/history/batch` without a valid `X-Device-Token` (lowercase hex, at most 128 characters) |
|    400 | `base_revision_required` | `PUT /v1/favorites` with a negative `baseRevision` |
|    400 | `validate`               | `POST /v1/atlas-ingest` whose `release` or `artist` fails validation: an `mbid` that is not a UUID, or a field over its cap |
|    400 | `invalid_path`           | `POST /v1/media-url`: `path` is malformed, names no library root, names a directory or something that is not a file, or the media signer does not take it as this library's music (`directMediaV1`); carries `X-Onebit-Error-Code` |
|    400 | `invalid_variant`        | `POST /v1/media-url`: `variant` is neither null nor a rendition id (1 to 128 bytes of `[a-z0-9-]`), a value of another type included, or the media signer does not take it (`directMediaV1`); carries `X-Onebit-Error-Code` |
|    400 | `body_incomplete`        | Under `/v1/uploads`: the body broke off, or brought nothing for 30 seconds or more; after a chunk's the session says where to go on |
|    400 | `invalid_request`        | `POST /v1/uploads/sessions`: the bridge takes none of the files the body names |
|    400 | `digest_mismatch`        | `PUT /v1/uploads/sessions/{sid}/files/{fid}`: the chunk is not the one its `Content-Digest` names, or the file it completes is not the one its `digest` names; the file stays as it was |
|    401 | `unauthorized`           | Missing / invalid bearer token (or pollSecret); a paired device's token under `/v1/uploads`, or an upload token anywhere else |
|    403 | `forbidden`              | Valid token, insufficient scope (reserved; no route sends it) |
|    403 | `demo_read_only`         | Demo bridge: the four upscale mutations (`POST /v1/upscale`, `POST /v1/upscale/batch`, `DELETE /v1/upscale/batches/{id}`, `DELETE /v1/upscale/variants`), `POST /v1/atlas-ingest`, `DELETE /v1/atlas-harvest/credential`, and `POST /v1/atlas-harvest/credential` while `atlas.harvestBaseUrl` is unset |
|    403 | `harvest_base_url_not_allowed` | `POST /v1/atlas-harvest/credential` whose `atlasBaseUrl` is not the configured `atlas.harvestBaseUrl`, in any mode |
|    403 | `fair_use_refused`       | `POST /v1/media-url`: the media signer refuses this library's music, which a client surfaces (`directMediaV1`); carries `X-Onebit-Error-Code` |
|    403 | `direct_media_required`  | `/v1/read` or `/v1/download` of a track's original on a bridge whose operator turned direct delivery on, after its library moved to it, from an app below the version the delivery policy names or naming none in `X-Client-Version`; never `/v1/download` while a bridge that serves a hosted library holds it for a lapse alone (its reasons exactly `lapsed`), and never `POST /v1/media-url`, which reads that version only to decide `signer_unavailable`; carries `X-Onebit-Error-Code` |
|    403 | `library_held`           | `/v1/read` or `/v1/download` of a track's original delivered directly, on a bridge whose operator turned direct delivery on, while its library is held or being deleted; on a bridge that serves a hosted library, either route for any track's bytes, a rendition's and a second root's file included (a track routed from an upstream server aside), while the library is held or being deleted, but `/v1/download` while it is held for a lapse alone (its reasons exactly `lapsed`), which is served; `POST /v1/media-url` of what either route would refuse so for playback, a lapse alone included, or where the media signer answers so with the library scope (`directMediaV1`); carries `X-Onebit-Error-Code` and `X-Onebit-Error-Scope: library`: the library's route is held, not one track |
|    403 | `sender_qualification_required` | Shared listening state v1, once sender qualification ships: a bearer not yet qualified as a sender asks for anything but `GET /v1/health` and the sender's two routes, refused before the route runs (reserved; no route sends it) |
|    403 | `backup_routing_stale`   | Shared listening state v1, once sender qualification ships: a protected write whose `X-Backup-Routing-Generation` is missing, malformed, repeated or not current, or a sender's choices made at a routing generation that is not current; nothing changes (reserved; no route sends it) |
|    404 | `not_found`              | Path does not exist in any library root (`/v1/list`, `/v1/stat`, `/v1/read`, `/v1/download`, `POST /v1/media-url`, `/v1/waveform`, `/v1/spectrum`, `/v1/lyrics`, `POST /v1/upscale`); an artwork or artist-image key that no track references; no booklet, custom cover, cached Atlas metadata or playlist for the key; `/v1/booklet` or `/v1/renderers` with the feature off; under `/v1/uploads`: the bridge takes no music from another bridge or has no library folder to put it in, or the token has no such session, or the session no such file |
|    404 | `no_image`               | Artwork / artist-image enrichment complete; no image exists upstream (terminal; **Retry missing** reopens an artist's ended portrait lookups). Also while enrichment is switched off on the bridge (not terminal: `202` again once it is on; not cached for good), and for an artist image while Deezer is switched off, or while every kept portrait lookup's name is ended or has failed five times in a row (not terminal either: the bridge retries a name a wait may change, at most six hours apart) |
|    404 | `variant_not_found`      | `/v1/download?variant=` (or `/v1/read`, or `POST /v1/media-url`'s `variant`) names no rendition of the track, or `DELETE /v1/upscale/variants` while upscaling is not active |
|    404 | `waveform_not_found`     | `GET /v1/waveform`: no waveform cached for the track yet |
|    404 | `spectrum_not_found`     | `GET /v1/spectrum`: no spectrum for the track yet |
|    404 | `lyrics_not_found`       | `GET /v1/lyrics`: no lyrics feature, or no lyrics for the track |
|    404 | `unknown_request`        | Pairing request ID unknown / cleaned up           |
|    404 | `pairing_not_supported`  | Bridge build doesn't expose tap-to-pair           |
|    404 | `pairing_code_not_supported` | Bridge doesn't issue pairing-link codes (`POST /v1/pairing/redeem`) |
|    404 | `events_not_supported`   | `GET /v1/events` on a demo bridge, or either event stream with no event broker running (`serve` always starts one); iOS falls back to polling |
|    404 | `smart_playlists_not_supported` | `smartPlaylists.enabled` is off (no `smartPlaylists` flag) — no `/v1/smart-playlists` |
|    404 | `local_outputs_not_supported` | `GET /v1/outputs` when `localOutputs` is absent (neither the MPD gate, `output.mpd` resolving on on a Linux host, nor the bridge's own player's gate holds), `GET /v1/outputs/{id}/reading` when `outputReading` is absent (`output.mpd` resolves off, or this host is not Linux), or `PUT /v1/outputs/{id}/dsd` when neither gate of `GET /v1/outputs` holds |
|    404 | `output_not_found`       | `GET /v1/outputs/{id}/reading`: `{id}` names no output of this bridge now, or names the bridge's own player (kind `bridge`); `PUT /v1/outputs/{id}/dsd`: `{id}` is not this bridge's player, or the route is not served (no `bridgeDSDChoice`) while `GET /v1/outputs` answers |
|    404 | `playlist_files_not_supported` | No playlist-file index (no `playlistFiles` flag) — no `GET /v1/playlist-files`; `serve` wires it on every bridge |
|    404 | `favorites_not_supported` | No favorites store, as on a demo bridge (no `favorites` flag) — no `/v1/favorites` |
|    404 | `playlist_backup_not_supported` | No playlist store, as on a demo bridge (no `playlistBackup` flag) — no `/v1/playlists` route |
|    404 | `playback_history_not_supported` | No history store, as on a demo bridge (no `playbackHistory` flag) — no `POST /v1/history/batch` or `GET /v1/history` |
|    404 | `atlas_not_supported`    | `atlas.enabled` is off (no `atlasEnrichment` flag) — no `POST /v1/atlas-ingest` or `GET /v1/atlas-meta/*` |
|    404 | `direct_media_not_supported` | `POST /v1/media-url` on a bridge that does not advertise `directMediaV1`; carries `X-Onebit-Error-Code` |
|    405 | `method_not_allowed`     | `/v1/media-url` with any method but POST; carries `Allow: POST` and `X-Onebit-Error-Code` |
|    404 | `harvest_not_supported`  | `POST /v1/atlas-harvest/credential` on a bridge that takes no harvest credential (harvest needs both `atlas.enabled` and `atlas.harvestEnabled`); the `DELETE` answers `204` there |
|    409 | `stale`                  | PUT `/v1/playlists/{id}` (no `baseLastModifiedAt`) or a whole-document PUT `/v1/favorites` (a bridge without `favoritesRevisions`) carried a `lastModifiedAt` strictly older than the stored copy, or a revisioned PUT `/v1/favorites` carried a `baseRevision` that is not the stored revision with a different body; body includes the full server copy when the bridge can re-read it (a tombstoned playlist has none). A playlist client accepts this and does not replace the row. `PUT /v1/outputs/{id}/dsd`: `baseRevision` is not the revision of the DAC's choice now |
|    409 | `base_mismatch`          | PUT `/v1/playlists/{id}` carried a `baseLastModifiedAt` that is not the stored stamp, and the body differs. An identical body is `200` and writes nothing. The bridge did not write. `server` is the stored playlist, possibly a tombstoned row; `server.deleted` is `true` then. Distinct from `stale` by the `error` string |
|    409 | `playback_not_stopped`   | `PUT /v1/outputs/{id}/dsd` while the bridge's player is not stopped: something plays, starts, pauses or releases, a release is unconfirmed, or the admin console's test tone holds the DAC (the tone itself changes neither `state` nor `playback` in `GET /v1/outputs`) |
|    409 | `dac_unavailable`        | `PUT /v1/outputs/{id}/dsd` while the bridge's player does not run, or no DAC it is bound to can be read |
|    409 | `dac_changed`            | `PUT /v1/outputs/{id}/dsd`: `dacKey` or `dacToken` is not the DAC the bridge reads now (another model, maker, firmware or unit, or a token from before the bridge's player restarted) |
|    409 | `mode_not_offered`       | `PUT /v1/outputs/{id}/dsd`: the DAC offers the mode at no rate |
|    409 | `dop_confirmation_required` | `PUT /v1/outputs/{id}/dsd`: a `dop` choice without `confirmDoP` where a rate DoP is offered at needs the user's confirmation |
|    409 | `first_use_unacknowledged` | `PUT /v1/outputs/{id}/dsd`: an earlier bridge's refusal of an explicit `native` or `dop` choice without `firstUseAcknowledged` whose transport's first use was not acknowledged at every rate, or which a listener rejected, on the DAC's firmware; this bridge's write refuses none (step 16) |
|    409 | `state_unreadable`       | `PUT /v1/outputs/{id}/dsd`: the player's DSD state did not open, or cannot be written |
|    409 | `root_not_mounted`       | Under `/v1/uploads`: the library's folder is not there, or reads as a volume that is not mounted |
|    409 | `offset_mismatch`        | `PUT /v1/uploads/sessions/{sid}/files/{fid}`: the chunk begins at another offset than the bridge holds the file up to, which is the body's `offset` |
|    409 | `commit_in_flight`       | A commit of an upload session, or its `DELETE`, while the bridge commits or removes it |
|    409 | `staging_lost`           | `PUT /v1/uploads/sessions/{sid}/files/{fid}`: what the bridge held of the file is gone from its disk; send the file in a new session |
|    409 | `no_replace_unsupported` | `POST /v1/uploads/sessions`: the library's storage has no way to add a file without the risk of replacing one |
|    409 | `storage_not_durable`    | `POST /v1/uploads/sessions`: the library's storage, or the one the files are prepared on, does not say that it keeps what is written to it |
|    409 | `operation_id_conflict`  | Shared listening state v1: other intent bytes under an `operationId` the bridge has bound; nothing changes (reserved; no route sends it) |
|    410 | `pairing_code_invalid`   | Pairing-link code unknown, already redeemed or expired, or its token revoked or expired since |
|    410 | `variant_stale`          | `?variant=`, or `POST /v1/media-url`'s `variant`: the source's mtime (beyond 2 s) or size changed since the rendition was made |
|    410 | `variant_missing_on_disk` | `?variant=`, or `POST /v1/media-url`'s `variant`: the rendition's row exists but its file is gone, is not a regular file, or is still arriving |
|    410 | `waveform_stale`         | `GET /v1/waveform`: the source changed (mtime beyond 2 s, or size) since the waveform was computed |
|    410 | `waveform_missing_on_disk` | `GET /v1/waveform`: the row exists but the sidecar file is gone |
|    410 | `spectrum_stale`         | `GET /v1/spectrum`: the source changed since the spectrum was computed |
|    410 | `playlist_files_stale`   | `GET /v1/playlist-files?after=`: the cursor's version is not the feed's (something a page could show changed since, or the request declares other formats in `X-Bridge-Formats`); start again from the first page |
|    410 | `manifest_cursor_view`   | `GET /v1/manifest?cursor=`: the cursor was made for other formats than the request declares in `X-Bridge-Formats`; start again from the first page |
|    410 | `lyrics_stale`           | `GET /v1/lyrics`: the lyrics source changed since extraction (a network-tier document never answers it) |
|    410 | `state_reset`            | Shared listening state v1: a linked cursor, a batch or an operation made at a generation the link no longer has; an operation not seen before, or bound by a `409` `stale` with no receipt, whose category's generation is no longer the one it was bound at or carries; or work pending since a category generation that is gone, once reconciling it by its `operationId` shows it never committed; reread the membership (reserved; no route sends it) |
|    413 | `too_large`              | Under `/v1/uploads`: more files than a check or a session takes, a body over 8 MiB, or a chunk whose `Content-Length` is more than its file has left |
|    413 | `request_too_large`      | Shared listening state v1: an identified history batch past 200 events or 4 MiB; nothing is written (reserved; no route sends it) |
|    429 | `rate_limited`           | Per-IP pairing rate-limit (a join request or a code redemption), or a per-token `/v1/manifest`, write or search rate-limit tripped; `POST /v1/media-url`: the media signer's per-library limit, with `Retry-After` of 1 to 3600 seconds |
|    429 | `backlog_full`           | `POST /v1/uploads/sessions` and a session's commit, on a library whose storage confirms later: too much of what the bridge received still waits for that. Nothing has failed, and `Retry-After` says when to ask again |
|    500 | `internal`               | Server-side failure                               |
|    500 | `persist_failed`         | The bridge could not write a harvest credential change (`POST /v1/atlas-harvest/credential` or `DELETE /v1/atlas-harvest/credential`), the token a pairing code redeems (`POST /v1/pairing/redeem`) or a DAC's DSD choice (`PUT /v1/outputs/{id}/dsd`: the bridge stopping, the route's time running out before the write, or a write that did not reach the state's file; nothing was written) |
|    500 | `persist_uncertain`      | `PUT /v1/outputs/{id}/dsd`: the choice reached the bridge's file and is not known to be kept, or an earlier write of the player's DSD state did and the bridge's player has not restarted since |
|    502 | `upnp_bad_res_url`       | `/v1/read` / `/v1/download` of a track proxied from an upstream UPnP server whose `<res>` URL could not be built |
|    502 | `upnp_upstream_unreachable` | `/v1/read` / `/v1/download` of a UPnP-proxied track: the request to the upstream server failed before it answered |
|    503 | `scan_in_progress`       | `/v1/manifest`, the artwork and artist-image routes or a cover route on a server built without its manifest provider, artwork cache or config; `serve` wires all three before it listens, so a running bridge never sends it, mid-scan included |
|    503 | `queue_full`             | Pending pairing requests at the cap, or `POST /v1/upscale` when every eligible file met a full transcode queue |
|    503 | `search_unavailable`     | `GET /v1/search` on a bridge whose SQLite driver has no FTS5 module (terminal) |
|    503 | `upscale_disabled`       | `POST /v1/upscale`, `POST /v1/upscale/batch` or `DELETE /v1/upscale/batches/{id}` while upscaling is not active (the flag off, or no usable `sox`), or for a `kind` whose own gate is off (`optimize` without `carPlayOptimize`, `pcm` without `dsdRender`); `GET /v1/upscale/batches` only on a server built without a batch coordinator, which `serve` never is |
|    503 | `upnp_server_offline`    | `/v1/read` / `/v1/download` of a UPnP-proxied track whose upstream server the bridge cannot currently reach |
|    503 | `stats_unavailable`      | `GET /v1/upscale/stats` or `GET /v1/analysis/stats` could not read its counts (a database fault, or its 2 s bound) |
|    503 | `unavailable`            | `GET /v1/events` or `GET /v1/pairing/{id}/events` at its subscriber cap; carries `Retry-After: 5` |
|    503 | `media_unavailable`      | `POST /v1/media-url`: direct delivery cannot be resolved now, and this bridge does not offer the track itself (the media signer gave no answer or cannot decide, and `/v1/read` would refuse this app the track too or the track's file changed meanwhile, else the answer is `bridge` with `signer_unavailable`; or what answered is not the signer, or gave an answer the bridge refuses; or the bridge's signer settings cannot run); may carry `Retry-After` of 1 to 60 seconds; carries `X-Onebit-Error-Code`; ask again later, and never fetch from the bridge for it |
|    503 | `upload_tokens_unreadable` | Under `/v1/uploads`: the bridge cannot read its upload tokens, so it can tell nobody's |
|    503 | `shutting_down`          | A commit of an upload session, as the bridge stops; commit again once it runs |
|    503 | `space_unknown`          | `POST /v1/uploads/sessions` and a chunk: the bridge cannot tell how much room it has, which is not "full" |
|    503 | `library_read_only`      | Under `/v1/uploads`: the bridge may not write to its library, or to the folder the files are prepared in |
|    503 | `storage_unavailable`    | A create or a commit of an upload session: the operator's limit for the library, or what the library holds, cannot be read |
|    503 | `library_unreadable`     | Under `/v1/uploads`: the bridge cannot read its library, or a folder of it on the way to a file that a check or a create names |
|    503 | `commit_unfinished`      | A commit of an upload session: the files are in the library, but the bridge could not write its list of them; commit again |
|    503 | `policy_unavailable`     | `/v1/read` or `/v1/download` of a track's original on a bridge whose operator turned direct delivery on, while the bridge holds no current delivery policy that decides it, or no library hold it can read and has confirmed; on a bridge that serves a hosted library, either route for any track's bytes (a track routed from an upstream server aside) while its library hold cannot be read, or reads active and is not confirmed, and a `/v1/download` under a lapse alone whose hold is no longer confirmed; `POST /v1/media-url` where the bridge or the media signer holds no current policy that decides the track, or where the library hold cannot be read or is unconfirmed (`directMediaV1`); carries `X-Onebit-Error-Code`; ask again later |
|    507 | `insufficient_storage`   | Under `/v1/uploads`: the library, or the folder the files are prepared in, has no room for a session's files as it is made, or for a chunk; or a commit's files would take the library over the limit its operator has set; the body also has `freeBytes`, `neededBytes` and `reclaimableBytes`, what emptying the bridge's trash would free |
|    507 | `insufficient_disk_space` | `POST /v1/upscale/batch` refused by its disk-space pre-flight; the body is `{error, projectedBytes, requiredBytes, availableBytes}`, with no `message` |

Three kinds of answer carry no JSON body. A path or method no route serves gets net/http's plain-text `404` or `405`. A route that serves file bytes (`/v1/read`, `/v1/download`, the artwork, cover, booklet, waveform and spectrum routes) answers an unsatisfiable `Range` with `http.ServeContent`'s plain-text `416`. For a track the bridge proxies from an upstream UPnP server, `/v1/read` and `/v1/download` relay that server's own status and body once it has answered.

### `/v1/manifest` rate limit (additive, since v1.2.x)

`/v1/manifest` is the bridge's most expensive endpoint — a 50k-track library produces a 100+ MB JSON stream. To protect against a misbehaving paired client (buggy build, future web admin) from exhausting bridge CPU + bandwidth, the bridge applies a per-token token-bucket limiter sized via `bridge.yaml`'s `limits.manifest.requestsPerMinute` (default `6`) and `limits.manifest.burst` (default `3`). Defaults allow the first 3 calls instant + one call every 10 s sustained — fits a typical iOS paginated scan flow.

On exceeded, the server responds:

- Status `429 Too Many Requests`
- Header `Retry-After: <seconds>` derived from the limiter's reservation delay (the honest cooldown)
- Body `{"error": "rate_limited", "message": "too many manifest requests; retry after the Retry-After window"}`

Clients SHOULD respect `Retry-After` rather than retrying immediately. iOS surfaces 429 as a generic transport error today; typed handling with Retry-After parsing is a Mirror-PR follow-up.

Operators can disable the limiter by setting `limits.manifest.requestsPerMinute: 0` in `bridge.yaml`.

### Write rate limit (additive, since v1.10)

Every **mutating** `/v1` route draws from a second per-token bucket, sized via `limits.write.requestsPerMinute` (default `120`) and `limits.write.burst` (default `300`). The routes covered are:

`POST /v1/upscale` · `POST /v1/upscale/batch` · `DELETE /v1/upscale/batches/{id}` · `DELETE /v1/upscale/variants` · `PUT /v1/playlists/{id}` · `DELETE /v1/playlists/{id}` · `PUT /v1/favorites` · `POST /v1/history/batch` · `POST /v1/atlas-ingest` · `POST /v1/atlas-harvest/credential` · `DELETE /v1/atlas-harvest/credential` · `PUT /v1/outputs/{id}/dsd`

Pairing routes are excluded: they are unauthenticated (no token to key a bucket on) and carry their own per-IP limiter. **Read routes are deliberately unlimited**, but for those under `/v1/uploads` (below) — the artwork sweep legitimately issues hundreds of requests in a burst, and a bucket there would break it. `POST /v1/media-url` is a read, and draws from no bucket of the bridge's.

**The routes under `/v1/uploads` draw from it as well, their reads among them** (`cloudCopyReceiverV1`): another bridge calls them, never the app, and any of them may count the library or read thousands of files. The one that does not is the chunk, `PUT /v1/uploads/sessions/{sid}/files/{fid}`: the create that made its session did. Their `429` `backlog_full` is no limit on requests, and has nothing to do with this bucket.

The response shape is identical to the manifest limit — `429`, `Retry-After: <seconds>`, `{"error": "rate_limited", "message": "too many write requests; retry after the Retry-After window"}`.

**The defaults are deliberately generous, and the burst is the number that matters.** The traffic shape being absorbed is a burst rather than a rate: a device returning from an offline window pushes every dirty playlist at once and then goes quiet. A burst of 300 covers far more than any real client sends; 120/min sustained still bounds a runaway roughly two orders of magnitude below an unlimited route. A client that legitimately trips this limit should be reported as a bug rather than worked around.

Operators can disable it with `limits.write.requestsPerMinute: 0`.

## Pairing URL scheme

Out-of-band setup path: the admin console emits a custom-scheme URL that carries everything the iOS app needs to add a bridge share in one tap (QR scan or deep link), so the operator never has to paste three separate fields by hand.

```text
onebit://pair?url=<https bridge URL>&urls=<every URL to try, newline-separated>&token=<base64url bearer>&code=<base64url one-time code>&fingerprint=<AB:CD:…:EF>&name=<library display name>
```

**Scheme.** The iOS app takes the link under two schemes, `onebit://pair` and `bridge://pair`, with the same host (`pair`) and the same query, and reads the two alike: `bridge://pair` from the start, `onebit://pair` since iOS app v2.2. Bridges up to and including v0.2.2 emit `bridge://pair`. The admin console emits `onebit://pair` since the bridge release after v0.2.2, because iOS 27 hands a `bridge://` URL to Apple's Watch app (`com.apple.Bridge`): a `bridge://` QR scanned with the Camera opens that app, not 1-bit. So an app older than v2.2 does not pair from the QR of a bridge after v0.2.2 (the three fields still pair it), while v2.2 and later pair from either bridge's QR. The bridge itself parses no pairing URL of either scheme.

**Query parameters** — `url`, `token`, `fingerprint` and `name` are required (iOS MUST reject URLs missing any of these); `urls` and `code` are optional:

| Name          | Value                                                                 |
|---------------|-----------------------------------------------------------------------|
| `url`         | The HTTPS URL iOS should dial, including `https://` scheme and port.  |
| `urls`        | Optional (additive). Every URL the device may dial, separated by newlines (`%0A` once encoded): `url` first, then the addresses `/v1/health` lists in `endpoints`, each once, so a device paired on one network has the others recorded and can roam without re-pairing. Absent when that list would hold `url` alone; a client that does not read it dials `url` alone. |
| `token`       | Raw bearer token (the same 43-char base64url string `bridge pair` prints). |
| `code`        | Optional (additive). A one-time code (the unpadded base64url encoding of 32 bytes: 43 characters, whose shape the bridge judges) that redeems once, within 10 minutes, for the device's token (`POST /v1/pairing/redeem`). Present in the links the admin console makes on a bridge that issues codes. |
| `fingerprint` | Server TLS cert SHA-256 in colon-delimited uppercase hex. Used for pinning. |
| `name`        | Human-readable library name (shown in the iOS UI). |

**`code`.** A client that understands `code` MUST redeem it over a connection pinned to the link's `fingerprint` before it stores anything, and store the token the redemption returns, never the link's `token`, which stops working at that moment. If the redemption is refused, the client shows the refusal and does not fall back to the link's `token`. A client that predates `code` ignores it, per the unknown-parameter rule below, and pairs with `token`, which is why `token` is still in the link.

**Encoding.** Each value is percent-encoded as a URI query component (RFC 3986): a space is `%20` and a literal `+` is `%2B`. iOS reads the query with Foundation's `URLComponents.queryItems`, which keeps a raw `+` as a plus, so a space written as `+` (the form encoding of Go's `url.Values.Encode`) arrives as a `+`. Bridges up to and including v0.2.0 wrote the library name that way, so a bridge named `My Library` pre-fills the pairing sheet with `My+Library`.

**`name` limits.** iOS refuses a pairing code whose `name` is empty, has leading or trailing whitespace (as `CharacterSet.whitespacesAndNewlines` trims it, which counts U+200B), is not valid UTF-8 once percent-decoded (it then has no value, and is reported missing), or is longer than 256 Characters (grapheme clusters). The bridge stores only names within all four: it caps them at 256 Unicode scalars, which is never more than 256 Characters.

Unknown query parameters MUST be ignored — future additive fields (e.g. a display hint for the pairing modal) stay at the same protocol version.

**iOS behaviour**: after parsing, the client runs the same `/v1/health` probe + authed `/v1/manifest?since=<future>` verify steps it uses for manual pairing, then persists the share on success. With a `code`, it redeems the code after the probe and verifies with the redeemed token. A malformed URL (missing fields, token/fingerprint fail regex sanity) is rejected before any network call.

The pairing URL is **additive** — bridges that don't ship the admin console (pre-0.0.x builds, bespoke integrations) still work fine with the three-field manual paste path.

## Golden fixtures

The canonical manifest payloads used as decode-test goldens are on the iOS side (`com.acoseac.dsdplayer/Tests/com_acoseac_dsdplayerTests/Fixtures/Bridge/`). Shared listening state v1's goldens are on the bridge, in `internal/api/statewire/testdata`, for the app's fixtures to copy; the bridge's other tests pin each shape where they build it. A schema change updates the bridge's tests and the iOS fixtures in the same PR pair.

## Updates

The bridge polls the GitHub Releases API on a background goroutine (`internal/updater`, 6 h cadence by default), caches the latest release tag, and exposes it to two surfaces:

1. **Admin console** — the dashboard's "Updates" tile shows current/available versions, last check time, and (when an update is available) an **Install & restart** button that downloads the archive, verifies SHA-256 from `checksums.txt` (and on macOS, codesign + notarization + Team-ID equality), atomically swaps the binary, arms a rollback marker, and triggers restart. Active downloads (`/v1/read` + `/v1/download` requests in flight) block install with a 409; an "Install anyway" affordance is available with explicit confirmation copy. Windows is supported alongside darwin/linux: when the bridge runs as an SCM service, the swap path stops the service before the rename and restarts it after; non-elevated Windows installs (Startup-folder layout) just rename without the SCM dance. The rename-trick works on Windows because `MoveFileEx(MOVEFILE_REPLACE_EXISTING)` is allowed against a running .exe — the kernel image-loader keeps the running process pointed at the old bytes while the directory entry is updated.
2. **`/v1/health`** — the four optional response fields documented above. iOS reads these and surfaces "Bridge update available" / "Bridge is older than recommended" hints in the Bridge Editor.

The CLI mirrors the admin-console flow: `bridge update --check` polls, `bridge update --yes` polls + installs (no admin console required for SSH-only operators).

**What goes out, and the off switch.** While update checks are on, the default, the bridge sends one unauthenticated `GET https://api.github.com/repos/acoseac/1-bit-bridge/releases/latest` when it starts and then once every check interval (6 h by default), and one more for each "Check now" or `bridge update`; the request carries a `User-Agent` naming the bridge's version, and nothing of the library. An install asks for the release again and downloads its archive, its `checksums.txt` and its `release-meta.json` from GitHub on top. Only the console's switch (Settings → Updates, or the gear on the Jobs page's "Update checks" card) turns the checks off or on in the running bridge, at once and without a restart; it writes an off to `bridge.yaml` as `update.checkEnabled: false`, and an on as no key. The console's off is decided and saved under the install marker's lock (`<dataDir>/update-state.lock`), which an install holds from just before its decision until after its swap: it waits for an install of another process (`bridge update`) that is past its decision, up to the lock's wait of 30 seconds, and lands after the swap, never between the install's last read of the switch and its swap; one that cannot hold the lock, another holder past that wait or a lock that fails, is refused with `409` `marker-locked`, nothing saved. On the bridge's Windows service, which such an install's swap stops before it moves the binary, the off is refused at once instead, with `409` `marker-locked` in words of its own, nothing saved, where the install marker names an install of another version that another process armed; the client turns the checks off again once the bridge answers. A save whose wait is cut short, by the bridge's stop or the request's end, answers `503` `stopping`, nothing saved; after it, or after no answer at all, a client reads the switch again once the bridge answers, and saves the off again if the checks are on. On a filesystem that keeps no locks the off is saved at once, since no install commits there. While an install is on probation and its crash rollback would put back a backup from before the switch (below), which refuses settings that write the key, the console refuses an off with `409` `update-checks-off-refused`, nothing saved; one whose backup does not answer the checks this asks of it (its settings check of the settings with the key written, its version, its settings check of them as they are, within 10 seconds) is refused with `409` `update-checks-off-unchecked`, and so is an off over an install marker the bridge cannot read while a backup stands beside the binary, or cannot be looked up, since what a start would roll back cannot be told from it; with no backup there the off is saved, since no start could put one back (a marker that is not there, or that does not parse, is no install, as at a start). Each of the probation's refusals says when the off can be saved, once the install is confirmed, and how to keep the checks off without the key: take `update.checkEnabled` out of `bridge.yaml`, set `BRIDGE_UPDATE_CHECK_ENABLED=false` in the service's environment, and restart the service; the marker's refusal gives that variable's route alone. An off whose save found the switch off before its turn, and another save turned on meanwhile, is refused with `409` `update-checks-changed`. `update.checkEnabled: false` written in `bridge.yaml` by hand, or `BRIDGE_UPDATE_CHECK_ENABLED=false` in the service's environment, takes effect when the service next starts, since the running service reads neither again. Where the variable is set, it sets the switch at every start of the service, over `bridge.yaml` and over what the console's switch saved.

Off, the bridge asks GitHub nothing and installs nothing new. Refused: the check at the bridge's start and every scheduled one; "Check now" (`POST /api/updates/check`, `409` `update-checks-off`) and `bridge update --check` (exit 1); and every new install, of a release an earlier check found too: the console's Install (`POST /api/updates/install`, `409` `update-checks-off`), `bridge update`'s (exit 1) and the auto-installer's (`autoInstall` keeps its setting and waits). When the console's switch turns the checks off, a check the service has under way is stopped where it is, and so is an install of the service's own, the console's Install or the auto-installer's, that has not reached its decision under the install marker's lock; an install past that decision finishes its swap. Never refused by the switch: the status (`GET /api/updates`), the console's Roll back (`POST /api/updates/rollback`), a start's rollbacks (below), the install's probation and its confirmation, and a restart the auto-installer deferred after its swap, which still fires once no download is in flight, inside the quiet hours, asking nothing. The status the console shows says the checks are off and shows nothing an earlier check found, and `/v1/health` advertises no update (above). Turned back on in the console, the next check comes a full interval later; a start of the service with them on checks at once.

`bridge update` reads the switch as the service's loader does, from its `bridge.yaml` and the environment the command runs in, when it starts, and from the same file and environment again as its install begins and at the install's decision under the install marker's lock: an off the console's switch saves while the command waits at its prompt or downloads refuses its install, unless `BRIDGE_UPDATE_CHECK_ENABLED` in the command's environment says on, which overrides the file; settings that no longer load refuse it too, and the running bridge is left unchanged. An off set only in the service's environment (a systemd unit, a compose file) must be in the shell's too for the command to see it. A release from before the switch knows neither the key nor the variable: it refuses settings that write `update.checkEnabled`, and checks for updates whatever `BRIDGE_UPDATE_CHECK_ENABLED` says. While the key is written, a start's crash rollback therefore does not put such a release back, and says why; before going back to one, by Roll back or by hand, turn the checks on with the console's switch, which removes the key, or delete the key from `bridge.yaml`. To keep the checks off where the bridge may go back to such a release, keep the key out of `bridge.yaml`, set `BRIDGE_UPDATE_CHECK_ENABLED=false` in the service's environment, and restart the service: the release rolled back to ignores the variable, so it checks for updates again once it runs.

Boot-time rollback: install records `<dataDir>/update-state.json` with the target version BEFORE swapping the binary, and keeps the previous binary beside it as `bridge.bak`. The new version is on probation until one of its starts has answered as ready (its API listener's accept loop, `GET /v1/health` and its store) and stayed up for 10 minutes: that start confirms the install (`installed`), and the boot after the confirmation removes `bridge.bak`. Each start of the new version counts itself in the marker before its first write, and takes the count back where it ends cleanly: a stop or a restart request, as soon as the stop arrives once the start has answered as ready, and once its teardown has run before that, so a start killed in its teardown before it was ready stays counted; a listener's bind refused for an address another process holds, an address the host does not have, or a permission the previous binary would meet too; a close of the tailnet listener that serve itself began. After 3 starts that did not end cleanly, the next start tries to put `bridge.bak` back before it writes anything: where it does, it holds the new version back from the auto-installer and vetoes its store migrations, and exits 75 (`EX_TEMPFAIL`) for the service manager to start the previous version. It does not where a migration of the store began under the install, where another version has opened the data dir since, or where `bridge.bak` reports another version than the one the install replaced, refuses the settings, does not answer the settings check, or predates it: that start says why, records it, and goes on. While the install awaits its confirmation after a start that did not end cleanly, only serve's own start migrates the store. From the first start of the new version until its confirmation, the auto-installer of a running start installs no other version over it where `bridge.bak` is there and the marker would not refuse the crash rollback, for at most 20 minutes of that process's uptime: each restart starts the 20 minutes again. A start of a version other than the target within 6 hours of the swap (the target never ran) restores `bridge.bak`, unless a version other than the backup's opened the data dir. A manual rollback via `POST /api/updates/rollback` restores it only while the new version has not opened the data dir: once it has, its migrations may have changed the database beyond what the previous binary reads, and the rollback is refused. Install, auto-install and rollback hold the data dir's update-state lock, and refuse on a filesystem that keeps no locks; update such a bridge with its service stopped.

**Auto-install (Phase C)** is opt-in via three `bridge.yaml` keys under `update:`, beside the check's off switch:

| Key                   | Default | Meaning                                                                                  |
|-----------------------|---------|------------------------------------------------------------------------------------------|
| `checkEnabled`        | `true`  | `false` turns the update check off, and with it every new install (above)                |
| `autoInstall`         | `false` | When `true`, every successful poll that surfaces an update triggers install + restart    |
| `quietHours`          | `""`    | Daily window in `HH:MM-HH:MM` form (server-local time). Empty = any time. Wraps midnight |
| `checkIntervalHours`  | `0`     | Override the default 6 h poll cadence. `0` = use the default. Clamped to a 1 h floor      |

Auto-install runs the same install path as the admin button (download → SHA-256 → codesign on macOS → atomic swap → arm rollback marker → restart). It defers to the next poll cycle when:

- `checkEnabled = false`, which also stops the poll itself
- `autoInstall = false`
- The wall-clock minute is outside `quietHours`
- The sessions tracker reports inflight `/v1/download` or `/v1/read` requests

**MinClientVersion compat gate** (implemented): on each install attempt, the bridge fetches a `release-meta.json` sidecar published alongside the GitHub Release archive — `{"version": "...", "minClientVersion": "...", "protocolVersion": ...}`. If any paired token's last-seen `X-Client-Version` is strictly below the candidate's `minClientVersion`, the auto-installer refuses with `ErrCompatGateRefused` and surfaces the reason in `/api/updates.deferredReason` (rendered as a yellow "deferred" line on the dashboard). Tokens that never sent `X-Client-Version` (older iOS builds) are skipped — refusing every install on their behalf would mean the gate never opens until they update.

Releases that don't ship `release-meta.json` (any pre-Phase-C build) are treated as "no floor" — the gate stays permissive so legacy releases keep installing.

The manual `bridge update --override-client-floor` flag bypasses the gate; the auto-installer never sets it.

**Trust boundary:** the install endpoint is the admin console's (same trust model as every other admin route — see `internal/admin/admin.go` doc comment), which a loopback bridge serves on loopback and, where its operator opened it there (`adminLANAddress`), on the home network with no login. There is intentionally no remote-trigger install from iOS. Operators install at the bridge host. The iOS app's role is awareness.

### Client version reporting

The iOS app sends an additive request header on every authenticated request:

```http
X-Client-Version: <CFBundleShortVersionString>
```

Example: `X-Client-Version: 1.2`. The bridge persists the most recent value per token (`auth.Token.LastClientVersion` in `<dataDir>/tokens.json`) so the updater can later refuse an auto-install whose `MinClientVersion` would orphan a still-active iOS build that hasn't shipped through the App Store yet.

The header is optional — older iOS clients that don't send it continue to authenticate normally. Bridges record nothing for those tokens, and the compat gate skips "version unknown" tokens rather than blocking on their behalf (see the **MinClientVersion compat gate** subsection above).

### Device recovery token (additive, since v1.6)

The iOS app sends a second additive header on every authenticated request:

```http
X-Device-Token: <lowercase-hex recovery token>
```

This is the client's durable, device-local recovery token (generated once and held in the Keychain with `kSecAttrSynchronizable=false`, so it survives an app reinstall but does not sync across devices via iCloud). It is the stable identity that per-device state — **playlist backups** and **playback history** — is scoped to, distinct from the bearer token (which is re-minted on every re-pairing).

On each authed request the bridge binds the presented `X-Device-Token` to the current bearer token's ID in its `device_registrations` table (debounced — at most one write per device/token pair per 5 minutes, and immediately on a binding change). The binding self-heals across re-pairings: a device presenting the same recovery token with a freshly minted bearer reattaches to its prior backups automatically.

The header is optional and validated as bounded lowercase hex (≤128 chars); malformed or absent values are ignored and simply skip the binding. The token is never echoed on the wire.

## Operator: TLS cert rotation

The bridge mints a self-signed ECDSA P-256 cert on first run with a **397-day validity window** (capped under Apple ATS's 398-day enforcement; an older cert is rejected at the iOS TLS handshake before fingerprint pinning can override it). Rotation is therefore an annual event — operators see a startup log warning at ≤30 days and the admin console / `bridge cert info` surface a yellow / red badge well before the cliff.

- **Inspect**: `bridge cert info` prints subject, fingerprint, not-before / not-after, and days-until-expiry. The admin dashboard shows the same fields under the "TLS fingerprint" panel and surfaces a yellow / red badge at ≤30 / ≤7 days respectively.
- **Rotate**: `bridge cert rotate [--yes]` regenerates both the cert and the key, prints the new fingerprint, and points the operator at the re-pair flow. Rotation is gated on a `--yes` confirmation prompt because **every paired device must re-pair**: iOS pins the cert fingerprint, and the new cert has a different fingerprint even if the key were preserved (the cert binary differs by serial number + NotBefore / NotAfter alone).

After `bridge cert rotate`, the operator must:

1. Restart the bridge service (`bridge serve` rereads cert + key from disk on startup; the running process keeps using its in-memory cert until it exits).
2. Re-pair every device. The admin console's existing "Pair new device" and per-token "Rotate" flows both emit fresh QR codes carrying the new fingerprint — no separate "fresh URL for everyone" button is needed because every URL is built from the live cert.

The CLI also surfaces `GET /api/cert` to the admin console (subject, fingerprint, NotBefore / NotAfter, daysUntilExpiry). Cert rotation itself stays CLI-only by design — exposing it via the admin console would mean a one-click action that strands every paired device, and the operator-restart step has no good web equivalent.

## Operator: Token lifecycle

`bridge pair --name <device>` mints a fresh 256-bit bearer token. Beyond that, the token surface supports rotation, expiry, and revocation:

- **List**: `bridge token list` — prints every paired token with ID, name, created/last-used timestamps, rotation marker, and expiry.
- **Rotate**: `bridge token rotate <id>` — replaces the raw bytes; ID, name, and CreatedAt are preserved; the previous raw token stops validating immediately. The device must scan a fresh pair URL (or paste the new raw token) to reconnect. The admin console's "Rotate" button does the same and emits a QR + pair URL inline.
- **Expire**: `bridge token expire --in <duration> <id>` (e.g. `24h`, `2160h` ≈ 90 days) sets a hard cutoff. `--clear` removes an existing expiry. The admin console's "Expiry…" button accepts the same shorthand. Validate rejects expired tokens; the iOS device gets a 401 and is expected to re-pair. An edit that would give a token back its access needs, once sender qualification ships, the token's current bearer qualified as a sender: refused, the command exits 1 with `expire: token <id>: current bearer requires sender qualification` and changes nothing, and a token its expiry bars is revoked and paired anew.
- **Revoke**: `bridge token revoke <id>` (or admin "Revoke" button) permanently deletes the row. Re-paring needs a fresh `bridge pair`.

The corresponding admin endpoints are:

- `POST /api/tokens/{id}/rotate` — emits the same `pairResult` shape as `POST /api/tokens` (raw, ID, fingerprint, pair URL, QR data URL).
- `PATCH /api/tokens/{id}` — body `{"expiresAt": "<RFC3339>"}` to set, `{"expiresAt": null}` to clear. Other fields ignored (reserved for future lifecycle work). An edit the CLI would refuse is answered `403` `sender_qualification_required`, changing nothing, once sender qualification ships: the `/v1` code as it is, beside the kebab-case codes the route's handler answers otherwise (`unknown-token`, `set-expiry`).

ProtocolVersion is unchanged for this surface — it's purely server-side + admin-UI work, no on-the-wire client contract to bump.

## Operator: Backup & restore

A snapshot bundles every file an operator would otherwise have to re-pair / re-scan to recover from corruption: the manifest SQLite database (`bridge.db`), the token store (`tokens.json`), the TLS material (`server.crt` + `server.key`), the live config (`bridge.yaml`), and, where they exist, the public-mode console account (`adminauth.json`), the Atlas harvest credential and cursor (`atlas-harvest.json`) and the player's identity (`player-uuid`). Snapshots land in `<dataDir>/backups/<timestamp>/` (UTC, Windows-friendly format `2006-01-02T15-04-05Z`). The bundle is permissioned 0700/0600.

**Sensitivity:** snapshots contain the TLS private key and token hashes — anyone with read access to a snapshot can impersonate the bridge or forge an authenticated request. Treat them as secret-grade material. The CLI prints this warning on every backup.

**Periodic snapshots.** `bridge serve` runs an automatic ticker alongside the manifest scanner (default cadence 24 h, retention 7 most-recent). Tune via `bridge.yaml`:

```yaml
backup:
  intervalHours: 24    # 0 disables the periodic ticker; the CLI still works
  keep: 7              # rotate older snapshots after each periodic run
```

**On-demand snapshot.** `bridge backup [--config bridge.yaml] [--keep N]` is safe to run while `bridge serve` is up: SQLite's `VACUUM INTO` on a WAL-mode database produces an atomic clean copy without locking out the running process.

**Restore.** Stop the bridge first. Then `bridge restore [--yes] <snapshot-dir>`. The CLI validates the snapshot's `manifest.json` schema version and refuses incompatible bundles. Per-file copies are atomic (temp + rename); a partial failure leaves each restored file internally consistent. The console account comes back with its sessions signed out. The player's identity is the snapshot's, over any the box has, so controllers see the player they knew; a `player-uuid` that does not hold one UUID fails the restore before any file is written (remove it from the snapshot to restore the rest and keep the box's identity). A file the snapshot does not hold, such as one added to the bundle after it was taken, is left as it is. After restore, start the bridge service.

**Why no admin-UI download button.** The admin console exposes `GET /api/backups` (list) and `POST /api/backups` (snapshot) but deliberately does NOT offer a snapshot download — a one-click web download for a bundle containing the TLS private key would be a credential extraction surface. Operators move snapshots offsite via `scp`/`rsync` against `<dataDir>/backups/`.

## Compatibility

Every bridge release speaks `protocolVersion 1`, the breaking-change boundary (see "Versioning"): pairings whose `protocolVersion` integers don't match are refused at `/v1/health`-check time, and every pairing within protocol 1 interoperates, though an app older than v2.2 pairs with a bridge after v0.2.2 through the three fields and not its QR code (see "Pairing URL scheme"). Additive features are gated by the health `features[]` capability keys (and per-endpoint `omitempty` fields), never by version comparisons, and absent capability keys read as "feature absent". This document therefore keeps no version table: what each release adds is in its release notes, the bridge's on [GitHub Releases](https://github.com/acoseac/1-bit-bridge/releases) and the app's in its [App Store](https://apps.apple.com/us/app/1-bit/id6762529497) version history.
