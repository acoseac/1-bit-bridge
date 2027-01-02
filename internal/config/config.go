// Package config loads and validates bridge.yaml (library roots, listen
// address, TLS paths, scan interval).
//
// Relative paths in the config file resolve against the config file's own
// directory, matching how most Unix tools handle config-relative paths.
package config

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/acoseac/1-bit-bridge/internal/baseurl"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/hostname"
	"github.com/acoseac/1-bit-bridge/internal/logging"
)

// numCPUMinusOne is the worker-pool size hint used by EffectiveWorkers.
// A package-level var (not a func declaration) so tests CAN swap it out
// without touching the runtime package directly — a func decl can't be
// reassigned, which made the original "so tests can override" rationale
// impossible to honor. Production code MUST NOT mutate it.
var numCPUMinusOne = func() int { return runtime.NumCPU() - 1 }

// validateLogger surfaces non-fatal config-validation warnings to the
// operator. Used today by `Validate()` to emit one entry per dropped
// CustomEndpoints item so silent prune-and-warn is observable.
var validateLogger = logging.Component("config")

// Config mirrors the on-disk bridge.yaml shape. See config/bridge.yaml.example.
type Config struct {
	LibraryRoots  []string `yaml:"libraryRoots"`
	ListenAddress string   `yaml:"listenAddress"`
	AdminAddress  string   `yaml:"adminAddress,omitempty"`
	// AdminLANAddress, set, is a private IP address of this box on which a
	// loopback install serves its console too, at adminAddress's port, to
	// devices on the network that address belongs to, with no login
	// (backlog B989). Empty, the default, is a console on loopback alone.
	// Only serve's start reads it to bind (internal/admin's ConsoleLANPlan).
	AdminLANAddress string `yaml:"adminLANAddress,omitempty"`
	DataDir         string `yaml:"dataDir"`
	TLSCertPath     string `yaml:"tlsCertPath,omitempty"`
	TLSKeyPath      string `yaml:"tlsKeyPath,omitempty"`
	ScanIntervalSec int    `yaml:"scanIntervalSec"`
	LibraryName     string `yaml:"libraryName"`
	// CustomEndpoints lets operators advertise URLs that aren't
	// discoverable from the host's interface table — e.g. a reverse
	// proxy, a port-forwarded WAN URL, or a non-default Tailscale
	// MagicDNS that the auto-detector didn't pick up. Each entry is
	// a complete URL ("https://my-bridge.example.com:7788") and is
	// surfaced to iOS via /v1/health and the admin endpoints panel.
	//
	// Validation: each entry must parse as an absolute URL with
	// scheme="https" — entries failing validation are dropped at
	// load with a `.warn` log and don't fail the whole config.
	//
	// Operators add entries via the admin console's Settings page;
	// hand-edits to bridge.yaml work too. Used as input to the cert
	// SAN gather (PR feat/tls-broader-sans) so that adding a new
	// custom DNS hostname here, then rotating the cert, makes that
	// URL TLS-handshake-compatible from iOS.
	CustomEndpoints []string             `yaml:"customEndpoints,omitempty"`
	Update          UpdateConfig         `yaml:"update,omitempty"`
	Backup          BackupConfig         `yaml:"backup,omitempty"`
	LibraryWatch    LibraryWatchConfig   `yaml:"libraryWatch,omitempty"`
	Upscale         UpscaleConfig        `yaml:"upscale,omitempty"`
	Analysis        AnalysisConfig       `yaml:"analysis,omitempty"`
	Fingerprint     FingerprintConfig    `yaml:"fingerprint,omitempty"`
	Duplicates      DuplicatesConfig     `yaml:"duplicates,omitempty"`
	SmartPlaylists  SmartPlaylistsConfig `yaml:"smartPlaylists,omitempty"`
	Upload          UploadConfig         `yaml:"upload,omitempty"`
	Library         LibraryConfig        `yaml:"library,omitempty"`
	Tailscale       TailscaleConfig      `yaml:"tailscale,omitempty"`
	Scanner         ScannerConfig        `yaml:"scanner,omitempty"`
	Limits          LimitsConfig         `yaml:"limits,omitempty"`
	Integrity       IntegrityConfig      `yaml:"integrity,omitempty"`
	Deployment      DeploymentConfig     `yaml:"deployment,omitempty"`
	Autocert        AutocertConfig       `yaml:"autocert,omitempty"`
	MDNS            MDNSConfig           `yaml:"mdns,omitempty"`
	DLNA            DLNAConfig           `yaml:"dlna,omitempty"`
	UPnPUpstream    UPnPUpstreamConfig   `yaml:"upnpUpstream,omitempty"`
	Enrich          EnrichConfig         `yaml:"enrich,omitempty"`
	Atlas           AtlasConfig          `yaml:"atlas,omitempty"`
	Artwork         ArtworkConfig        `yaml:"artwork,omitempty"`
	Metrics         MetricsConfig        `yaml:"metrics,omitempty"`
	Demo            DemoConfig           `yaml:"demo,omitempty"`
	Retention       RetentionConfig      `yaml:"retention,omitempty"`
	Output          OutputConfig         `yaml:"output,omitempty"`
	// DirectMedia and Mirror are set through the environment alone and fail
	// closed (directmedia.go, backlog B1004).
	DirectMedia DirectMediaConfig `yaml:"directMedia,omitempty"`
	Mirror      MirrorConfig      `yaml:"mirror,omitempty"`
	CloudCopy   CloudCopyConfig   `yaml:"cloudCopy,omitempty"`

	// DisableHTTP3 prevents the server from binding UDP ports and
	// advertising Alt-Svc headers for HTTP/3 upgrades. Defaults to false.
	DisableHTTP3 bool `yaml:"disableHttp3,omitempty"`

	// playerGOOS is the host Validate judges output.player for, "" for
	// runtime.GOOS (playerPlatform): the seam a test of the Linux-only
	// refusal sets.
	playerGOOS string
	// legacyDSD is the start's scope of the legacy DSD keys' warnings
	// (WarnLegacyDSDKeysIn), nil for a config no start gave one: Clone keeps
	// it, shared, since it is the start's and not the value's.
	legacyDSD *LegacyDSDWarnings
	// envSet is the yaml path of each leaf a BRIDGE_* variable set at the
	// load that made this config (applyEnvOverrides), sorted, nil for a
	// config no load made: the live holder's save writes the file's own
	// value for each one an update left as it was (filedEnvValues, backlog
	// B761). Clone copies it.
	envSet []string
	// envUnparsed is the yaml path of each direct-media leaf a variable set
	// at that load to a value that does not parse (applyFailClosed), sorted,
	// each in envSet too: the leaf holds its restrictive side, and
	// DirectMediaCannotRun names it. Clone copies it.
	envUnparsed []string
	// filed is the yaml path of each of those leaves that the holder's save
	// writes as the file holds it, which that save writes as no key at its
	// zero value, whatever the field's tag (filedEnvValues, marshal). It is
	// set on that save's copy alone, and Clone drops it.
	filed []string
	// fileLANKey is the adminLANAddress key of the file the load that made
	// this config read, as its bytes held it (LANKeyOf, backlog B989): its
	// presence, empty or not, and its own value, apart from what a variable
	// made of the leaf. Clone copies it.
	fileLANKey LANKey
	// filedStagingDir is upload.stagingDir as that file writes it, before any
	// variable, and filedStagingAt the folder it names beside the file, both
	// empty where it names none (backlog B1946). A writer outside the live
	// holder saves the first (KeepFiledSwitches), and asks for the second
	// before it adds a library root (CheckFiledStagingOverlap). Clone copies
	// them.
	filedStagingDir, filedStagingAt string
	// filedLibraryLimitFile is upload.libraryLimitFile as that file writes it,
	// before any variable, which the same writers save (backlog B2004). Clone
	// copies it.
	filedLibraryLimitFile string
	// filedCloudCopy is the cloudCopy block as that file writes it, before any
	// variable, which the same writers save (backlog B2023). Clone copies it.
	filedCloudCopy CloudCopyConfig
	// filedReceiver is upload.receiver as that file writes it, before any
	// variable, which the same writers save (backlog B2023). Clone copies it.
	filedReceiver bool
	// filedReceiverProof and filedReceiverBacklog are
	// upload.receiverProofFile and upload.receiverMaxBacklogBytes as that file
	// writes them, before any variable, which the same writers save (backlog
	// B2023). Clone copies them.
	filedReceiverProof   string
	filedReceiverBacklog int64
}

// OutputConfig is the bridge reporting the player beside it. MPD is
// auto (the default, including an empty value), on, or off. Endpoint,
// Conf and Password are the optional overrides bridge output player
// takes. Password is not a JSON field: a settings response must not
// carry it. Player is the bridge as a player itself (B470), apart from
// MPD: Mode stays MPD's alone, and PlayerEnabled is the player's own
// predicate.
type OutputConfig struct {
	MPD      string `yaml:"mpd,omitempty"`
	Endpoint string `yaml:"endpoint,omitempty"`
	Conf     string `yaml:"conf,omitempty"`
	Password string `yaml:"password,omitempty" json:"-"`
	// LoopbackPort is the port of the loopback track route, which serves
	// the bridge's own tracks on 127.0.0.1 and ::1 to the MPD beside it
	// while output.mpd resolves on. Nil is DefaultLoopbackPort. 0 is a
	// port the kernel picks, for tests: MPD keeps the route's URLs in its
	// queue, so a real bridge wants the same port after a restart.
	LoopbackPort *int `yaml:"loopbackPort,omitempty"`
	// Player is output.player (PlayerConfig).
	Player PlayerConfig `yaml:"player,omitempty"`
}

// DefaultLoopbackPort is the loopback track route's port when
// output.loopbackPort is not set: the next after the API (7788), the
// console (7789) and the DLNA listener (7790).
const DefaultLoopbackPort = 7791

// EffectiveLoopbackPort is output.loopbackPort, or DefaultLoopbackPort
// when it is not set.
func (o OutputConfig) EffectiveLoopbackPort() int {
	if o.LoopbackPort == nil {
		return DefaultLoopbackPort
	}
	return *o.LoopbackPort
}

// Mode is auto, on or off. An empty value is auto. Anything else is
// empty, which Validate refuses.
func (o OutputConfig) Mode() string {
	switch strings.ToLower(strings.TrimSpace(o.MPD)) {
	case "", "auto":
		return "auto"
	case "on":
		return "on"
	case "off":
		return "off"
	default:
		return ""
	}
}

// OutputProblem is the refusal Validate makes of one output setting
// (OutputConfig.Problem): the setting, and why, in words that carry no
// value. What is refused there is often something pasted onto the wrong
// line (MPD's password or a DAC's serial on output.mpd's, a serial of digits
// on output.loopbackPort's), and bridge serve, bridge doctor and init print
// the refusal, so it is never quoted (B505's round-2 review).
type OutputProblem struct {
	// Setting is the setting's path, output.mpd or output.loopbackPort.
	Setting string
	// Why is the reason, with no value in it.
	Why string
}

// Error is the setting and the reason.
func (p *OutputProblem) Error() string { return p.Setting + ": " + p.Why }

// Problem is the refusal Validate makes of the output block, an
// *OutputProblem, or nil: an output.mpd that is not auto, on or off, or an
// output.loopbackPort that is not a port, the first of WithoutRefused's. The
// player block is never one (PlayerEnabled turns the player off instead).
func (o OutputConfig) Problem() error {
	if _, refused := o.WithoutRefused(); len(refused) > 0 {
		return refused[0]
	}
	return nil
}

// WithoutRefused is o less each setting Validate refuses, with the refusal
// of each, in the order Problem checks them: what bridge init's rewrite
// keeps of a block that decodes, which Load refuses for those settings
// alone.
func (o OutputConfig) WithoutRefused() (OutputConfig, []*OutputProblem) {
	var refused []*OutputProblem
	if o.Mode() == "" {
		refused = append(refused, &OutputProblem{Setting: "output.mpd", Why: "that value is not auto, on or off"})
		o.MPD = ""
	}
	if p := o.LoopbackPort; p != nil && (*p < 0 || *p > 65535) {
		refused = append(refused, &OutputProblem{Setting: "output.loopbackPort", Why: "that value is not a port (0 to 65535)"})
		o.LoopbackPort = nil
	}
	return o, refused
}

// MetricsConfig controls who may scrape /metrics without a session.
//
// In loopback mode (the default) the console's own boundary admits this
// host and nothing else, /metrics included, and this list plays no part:
// on a single box the operator IS the loopback, and anything that can
// reach 127.0.0.1 already owns the token store and the SQLite file.
//
// In public mode /metrics is a console page like any other, which a
// signed-in session reads. A scraper holds no session, so AllowCIDRs
// names the networks it may scrape from without one (a cluster's
// monitoring subnet, a Prometheus outside the container's network
// namespace), over a direct connection: a request carrying a proxy's
// forwarding header is refused whatever its source. Nothing is implied,
// loopback included (backlog B171): a proxy or relay on the bridge's own
// host arrives from 127.0.0.1 too, so list 127.0.0.1/32 (and ::1/128) for
// a scraper on this host only when nothing on this host relays
// connections to the console.
//
// Deliberately CIDRs and not a scraper credential: a scraper holding a
// session would be a scraper holding an admin credential. A network
// range is the smaller grant.
type MetricsConfig struct {
	// AllowCIDRs are the networks permitted to scrape /metrics without a
	// session in public mode, in CIDR form ("10.0.0.0/8", "fd00::/8",
	// "127.0.0.1/32"). Loopback is not implied. An unparseable entry is
	// skipped when a request is judged, never fatal (it can only narrow
	// the list), and nothing warns about it at load.
	AllowCIDRs []string `yaml:"allowCidrs,omitempty"`
}

// CloudCopyConfig is the copying of this bridge's music to its owner's library
// in 1-bit Cloud (internal/cloudcopy, backlog B2023): the sign-in there, the plan
// of a copy, and the copy. Read at the start, so a change takes a restart.
type CloudCopyConfig struct {
	// Enabled offers all of it on the console, where the bridge is one that may
	// (CloudCopyOffered). Absent, it is on (backlog B2059), and no load fills
	// that in, so that a save writes no cloudCopy block into a file without one:
	// 0.2.4 and older refuse to start with a key they do not know. Off, nothing
	// of it runs; on, the bridge still asks 1-bit Cloud nothing before somebody
	// has pressed a button there.
	Enabled *bool `yaml:"enabled,omitempty"`
}

// DemoConfig configures the read-only public demo posture (the
// bridge.1-bit.app fixture the iOS app's "Add demo bridge" action points
// at — see ops/deployment-runbook.md "Demo bridge"). When enabled, the
// server deliberately does NOT wire the three user-data stores (playlist
// backup, favorites, playback history) nor the device registrar: every
// user-data mutation endpoint returns its existing typed 404, /v1/health
// honestly drops the five corresponding feature flags (playlistBackup,
// playlistsCrossDevice, favorites, playbackHistory, playbackHistoryRead)
// and advertises `demoMode` instead, and demo clients leave no device
// rows behind. Read surfaces (manifest, streaming, artwork, waveforms,
// analysis scalars, smart playlists) are unaffected. ProtocolVersion
// stays 1 — everything here is additive or an honest absence.
//
// RestartRequired: store wiring happens at boot.
type DemoConfig struct {
	// Enabled switches the bridge into the read-only demo posture.
	Enabled bool `yaml:"enabled,omitempty"`

	// TokenSHA256 optionally seeds one config-pinned bearer token so a
	// client can ship a baked-in credential that survives a dataDir /
	// tokens.json wipe (a re-minted random token would strand every
	// installed app until its next release — the reason this exists).
	// The value is the lowercase hex SHA-256 of the raw token; the raw
	// token itself never appears in the config. Empty means "no static
	// token" — only `bridge pair`-minted tokens authenticate. Normal
	// minted tokens keep working alongside the static one.
	TokenSHA256 string `yaml:"tokenSHA256,omitempty"`
}

// UPnPUpstreamConfig governs the opt-in "ingest an upstream UPnP/DLNA
// MediaServer" feature — the bridge runs an SSDP M-SEARCH client for
// `device:MediaServer:1`, walks the discovered server's "Browse Folders"
// view into its own manifest, and proxies file reads to iOS over the
// bridge's authed/pinned HTTP transport. Companion to the DLNA
// MediaServer + Discovery sections — this one points OUTWARD, those
// inward (server self + renderer discovery).
//
// **LAN-only** by design: SSDP multicast can't traverse Tailscale. The
// upstream MediaServer must live on the same network segment as the
// bridge; the iOS client reaches the bridge over any transport (LAN /
// Tailscale / public mode) since the bridge proxies the file bytes.
//
// **Public-mode refusal**: Config.Validate refuses Enabled=true on a
// public bridge — SSDP multicast (LAN-only by spec) AND the upstream's
// RFC1918 byte URLs (e.g. http://192.168.0.62:8200/...) are both
// unreachable from a public VPS. Same gate class as mdns.enabled and
// DLNA.Enabled — see Validate() for the error string.
//
// **Source-of-truth for identity is the upstream's filesystem-tree
// view** ("Browse Folders" on MiniDLNA, container id "64"). The bridge
// reconstructs a stable path (`<prefix>/Artist/Album/NN - Title.ext`)
// from the directory chain, hashes that to the trackID iOS persists,
// and re-resolves the volatile <res> URL at fetch time.
type UPnPUpstreamConfig struct {
	// Enabled flips the feature on. Default false — discovery only
	// runs when an operator opts in (the M-SEARCH cadence is mild
	// but the feature is meaningless without at least one Server
	// entry, and we don't want to invite questions from users who
	// only have a single-direction DLNA setup).
	Enabled bool `yaml:"enabled,omitempty"`

	// Servers configures the upstream MediaServers the bridge should
	// ingest. Empty list means "discovery only, log what we find but
	// don't walk anything" — useful for an operator to learn the
	// UDN of their 2Go before adding a per-server entry.
	Servers []UPnPUpstreamServerConfig `yaml:"servers,omitempty"`

	// MSearchIntervalSeconds is the discovery cadence. Default 60s —
	// twice the renderer side's 30s because MediaServers are
	// always-on devices, not phones that flap online/offline.
	MSearchIntervalSeconds int `yaml:"msearchIntervalSeconds,omitempty"`

	// ServerTTLSeconds is the staleness window. Default 180s — ~3
	// missed M-SEARCH cycles of grace, strict enough that a server
	// gone for a few minutes drops from the live host:port
	// resolver. MUST be > MSearchIntervalSeconds (Validate
	// enforces).
	ServerTTLSeconds int `yaml:"serverTTLSeconds,omitempty"`
}

// UPnPUpstreamServerConfig is one per-upstream entry under
// UPnPUpstream.Servers.
type UPnPUpstreamServerConfig struct {
	// Name is the operator-visible label (logs, admin console). Required.
	Name string `yaml:"name"`

	// UDN matches the upstream's `uuid:<uuid>` so SSDP-discovered
	// host:port + control URL flow to this entry. Either UDN or
	// ManualDescriptionURL is required.
	UDN string `yaml:"udn,omitempty"`

	// ManualDescriptionURL is a fallback for networks where SSDP
	// multicast doesn't reach the bridge (operator pastes the
	// /rootDesc.xml URL from the upstream's admin page). Either
	// UDN or this is required.
	ManualDescriptionURL string `yaml:"manualDescriptionURL,omitempty"`

	// PathPrefix is prepended to every track's manifest Path so
	// multi-upstream setups can't collide. Defaults to a sanitized
	// form of Name when omitted. The trackID hashes on this prefix
	// — changing it after a scan re-keys every track.
	PathPrefix string `yaml:"pathPrefix,omitempty"`

	// RootObjectID is the ContentDirectory id whose subtree the
	// walker traverses. Defaults to "64" (MiniDLNA's Browse Folders
	// — the real filesystem view, the stable-identity source). Set
	// explicitly for non-MiniDLNA servers that expose the
	// filesystem view under a different id.
	RootObjectID string `yaml:"rootObjectID,omitempty"`

	// SkipTopLevelContainers is a case-insensitive list of folder
	// titles to skip at the root of the walk (e.g. "System Volume
	// Information" on the 2Go's FAT card).
	SkipTopLevelContainers []string `yaml:"skipTopLevelContainers,omitempty"`
}

// Default-rooting constants for UPnPUpstreamConfig — exported so the
// scanner/ingest layer reads the same constants the validator enforces.
const (
	DefaultUPnPUpstreamMSearchInterval = 60 * time.Second
	DefaultUPnPUpstreamServerTTL       = 180 * time.Second
	DefaultUPnPUpstreamRootObjectID    = "64"
)

// EffectiveMSearchInterval returns the operator value when positive,
// otherwise the default.
func (u UPnPUpstreamConfig) EffectiveMSearchInterval() time.Duration {
	if u.MSearchIntervalSeconds > 0 {
		return time.Duration(u.MSearchIntervalSeconds) * time.Second
	}
	return DefaultUPnPUpstreamMSearchInterval
}

// EffectiveServerTTL returns the operator value when positive,
// otherwise the default.
func (u UPnPUpstreamConfig) EffectiveServerTTL() time.Duration {
	if u.ServerTTLSeconds > 0 {
		return time.Duration(u.ServerTTLSeconds) * time.Second
	}
	return DefaultUPnPUpstreamServerTTL
}

// EffectiveRootObjectID returns the configured id or the MiniDLNA
// default ("64", Browse Folders).
func (s UPnPUpstreamServerConfig) EffectiveRootObjectID() string {
	if id := strings.TrimSpace(s.RootObjectID); id != "" {
		return id
	}
	return DefaultUPnPUpstreamRootObjectID
}

// Validate the upnpUpstream block. Called from Config.Validate. Returns
// nil when the block is disabled or empty so an off-by-default operator
// pays no cost.
func (u UPnPUpstreamConfig) Validate() error {
	if !u.Enabled {
		return nil
	}
	// A negative cadence is always a typo — reject it loudly instead of
	// letting EffectiveMSearchInterval's `> 0` guard silently substitute
	// the default (the standardized negative-handling from the r1 review).
	if u.MSearchIntervalSeconds < 0 || u.MSearchIntervalSeconds > maxIntervalSeconds {
		return fmt.Errorf("upnpUpstream.msearchIntervalSeconds: must be between 0 and %d (0 uses the default)", maxIntervalSeconds)
	}
	if u.ServerTTLSeconds < 0 || u.ServerTTLSeconds > maxIntervalSeconds {
		return fmt.Errorf("upnpUpstream.serverTTLSeconds: must be between 0 and %d (0 uses the default)", maxIntervalSeconds)
	}
	// Compare EFFECTIVE durations — raw-field comparison would falsely
	// pass when one side is 0 (which silently falls back to the default),
	// e.g. raw {MS: 120, TTL: 0} satisfies "0 <= 120" yet the effective
	// {MS: 120s, TTL: 180s} pair is in fact valid. The effective-pair
	// form also surfaces an *inconsistent* operator-supplied pair like
	// raw {MS: 240, TTL: 0} → effective MS=240s, TTL=180s as the
	// genuine misconfiguration it is.
	ms := u.EffectiveMSearchInterval()
	ttl := u.EffectiveServerTTL()
	if ttl <= ms {
		return fmt.Errorf(
			"upnpUpstream: serverTTLSeconds must be > msearchIntervalSeconds, each as it takes effect (0 is the default, %v and %v) — otherwise still-online servers evict between cycles",
			DefaultUPnPUpstreamServerTTL, DefaultUPnPUpstreamMSearchInterval)
	}
	seenPrefix := make(map[string]int, len(u.Servers))
	seenUDN := make(map[string]int, len(u.Servers))
	for i, s := range u.Servers {
		if strings.TrimSpace(s.Name) == "" {
			return fmt.Errorf("upnpUpstream.servers[%d]: name is required", i)
		}
		hasUDN := strings.TrimSpace(s.UDN) != ""
		hasURL := strings.TrimSpace(s.ManualDescriptionURL) != ""
		if !hasUDN && !hasURL {
			return fmt.Errorf(
				"upnpUpstream.servers[%d]: either udn or manualDescriptionURL is required",
				i)
		}
		// Normalize the way the walker does: trim spaces AND surrounding
		// slashes. Otherwise "Chord 2Go" and "Chord 2Go/" would slip past
		// this check yet collide at walk time.
		prefix := strings.Trim(strings.TrimSpace(s.PathPrefix), "/")
		if prefix == "" {
			prefix = strings.Trim(strings.TrimSpace(s.Name), "/")
		}
		if prefix == "" {
			// Name/pathPrefix were only slashes/whitespace (e.g. "///").
			// An empty prefix would route this upstream's tracks at the
			// library root, tangling them with local paths — reject loudly.
			return fmt.Errorf(
				"upnpUpstream.servers[%d]: resolved path prefix is empty (name and pathPrefix are only slashes/whitespace)",
				i)
		}
		if other, dup := seenPrefix[strings.ToLower(prefix)]; dup {
			return fmt.Errorf(
				"upnpUpstream.servers[%d]: its path prefix (pathPrefix, or name when that is empty) collides with servers[%d]'s",
				i, other)
		}
		seenPrefix[strings.ToLower(prefix)] = i
		if hasUDN {
			udn := strings.ToLower(strings.TrimSpace(s.UDN))
			if other, dup := seenUDN[udn]; dup {
				return fmt.Errorf(
					"upnpUpstream.servers[%d]: udn duplicates servers[%d]",
					i, other)
			}
			seenUDN[udn] = i
		}
	}
	return nil
}

// EnrichConfig governs the background enricher: whether it runs, and where
// it looks. It sends the artist and album names a library's files carry to
// MusicBrainz, the release IDs it finds to the Cover Art Archive, and artist
// names to Deezer for portraits.
//
// enabled is the off switch for all of it (backlog B617): false, and the
// enricher asks none of the three, nor a mirror set below, nor Atlas for a
// premium cover, the Atlas harvest's premium covers included, and acoustic
// fingerprinting stops with it, since its answers feed nothing else.
// deezerEnabled stops the Deezer portrait lookups alone, the one lookup a
// mirror cannot redirect. Both are on when absent, both apply while the
// bridge runs, and only an explicit false is written: the console's save of
// on writes no key. What was fetched before stays and is served: the IDs in
// the rows, the covers and portraits in the artwork cache. The rest of the
// Atlas harvest (which still submits the library's artist and release IDs)
// and its lyrics tier, the update check and certificate renewal are separate,
// and these stop none of them.
//
// The base URLs point MusicBrainz and the Cover Art Archive at a self-hosted
// 1-bit-atlas mirror; empty fields fall back to the public services. Set
// musicbrainzBaseURL to "https://<atlas-host>/ws/2" and coverArtBaseURL to
// "https://<atlas-host>": atlas implements exactly the release/artist search
// + lookup and the /release/{mbid}/front-{250,500,1200} cover endpoints the
// enricher uses, so no other change is needed. A mirror keeps those two
// lookups on your own network; the Deezer portrait lookups still go to
// Deezer unless deezerEnabled is false. Env: BRIDGE_MUSICBRAINZ_BASE_URL /
// BRIDGE_COVERART_BASE_URL.
//
// A base URL may carry a mirror's credential, `https://user:password@host/ws/2`
// or a token written as the user name (`https://TOKEN@host/ws/2`). The enricher
// sends it as HTTP Basic authentication and builds no request URL from it, so
// no log line, error or skip detail names it (backlog B69). Only the settings
// console shows it, as the value it edits.
type EnrichConfig struct {
	// Enabled turns the enricher on or off. Nil (the default) and true are
	// on; only an explicit false stops it. A pointer so an absent key is
	// told apart from an explicit false, the shape SmartPlaylistsConfig.Enabled
	// has. Read through EffectiveEnabled, never directly.
	Enabled *bool `yaml:"enabled,omitempty"`
	// DeezerEnabled turns the Deezer artist-portrait lookups on or off, the
	// same way. Off, a track enriched meanwhile is stamped keeping the
	// lookup, which the enricher makes once Deezer is on again (backlog
	// B761). Read through EffectiveDeezerEnabled, never directly.
	DeezerEnabled *bool `yaml:"deezerEnabled,omitempty"`
	// MusicBrainzBaseURL overrides the MusicBrainz ws/2 API root.
	// Default (empty): DefaultMusicBrainzBaseURL.
	MusicBrainzBaseURL string `yaml:"musicbrainzBaseURL,omitempty"`
	// CoverArtBaseURL overrides the Cover Art Archive root.
	// Default (empty): DefaultCoverArtBaseURL.
	CoverArtBaseURL string `yaml:"coverArtBaseURL,omitempty"`
	// CoverSize is the pixel tier the enricher fetches NEW album covers
	// at (CAA's native tiers: 250 / 500 / 1200). Default (0): 1200 —
	// matches the scan-time local-artwork ceiling so enriched and
	// curated covers land in the same quality class (iPad hero / Now
	// Playing surfaces want ~1200 px). Existing covers cached at
	// another tier are NEVER re-fetched (ensureArtworkCached counts a
	// cover at any supported size as cached; a mass CAA re-crawl is the
	// failure this guard exists to prevent), and /v1/artwork's size
	// ladder serves whichever tier exists.
	CoverSize int `yaml:"coverSize,omitempty"`
}

// DefaultMusicBrainzBaseURL and DefaultCoverArtBaseURL are what an empty
// enrich base stands for: the public MusicBrainz ws/2 root and the Cover Art
// Archive's, which the enricher asks where no mirror is set.
// internal/enrich's DefaultMusicBrainzBase and DefaultCoverArtBase are the
// source of truth, written out here rather than imported, since this package
// depends on no feature package; cmd/bridge, which imports both, pins the two
// pairs equal (TestEnrichBaseDefaultsAgree). bridge init's rewrite writes no
// key for a base the config it replaces gives as either.
const (
	DefaultMusicBrainzBaseURL = "https://musicbrainz.org/ws/2"
	DefaultCoverArtBaseURL    = "https://coverartarchive.org"
)

// EffectiveCoverSize resolves CoverSize's zero default (1200). Values
// are validated at load (Config.Validate) so this stays a pure default
// resolver.
func (e EnrichConfig) EffectiveCoverSize() int {
	if e.CoverSize == 0 {
		return 1200
	}
	return e.CoverSize
}

// EffectiveEnabled resolves Enabled's nil-means-on default: whether the
// enricher runs. Every reader goes through it, since a bare nil check would
// read a config that says nothing as off.
func (e EnrichConfig) EffectiveEnabled() bool { return e.Enabled == nil || *e.Enabled }

// EffectiveDeezerEnabled resolves DeezerEnabled's nil-means-on default:
// whether the enricher asks Deezer for artist portraits.
func (e EnrichConfig) EffectiveDeezerEnabled() bool {
	return e.DeezerEnabled == nil || *e.DeezerEnabled
}

// LibraryConfig governs operations that MUTATE library content.
//
// AllowDelete is its own gate, deliberately NOT folded into upload.enabled:
// enabling an additive feature must never silently enable a destructive one.
// It defaults OFF, and the zero value is that default.
//
// Deleting moves a file into <root>/.bridge-trash/<stamp>/ rather than
// unlinking it — recoverable for TrashTtlSeconds, and NOT reclaimed until the
// operator purges. That is the honest tension: trash does not free space, which
// is why the console reports reclaimable bytes beside free ones.
type LibraryConfig struct {
	AllowDelete bool `yaml:"allowDelete,omitempty"`

	// TrashTtlSeconds resolves to internal/trash's default at zero AND at a
	// negative value.
	TrashTtlSeconds int `yaml:"trashTtlSeconds,omitempty"`
}

// UploadConfig governs the admin console's file-upload surface.
//
// Enabled defaults to OFF, and the zero value IS that default. Every other
// feature that commits an operator to gigabytes, CPU, a third-party key or an
// open endpoint ships off (upscale, autoOptimize, analysis, fingerprint, atlas,
// libraryWatch); upload is an open WRITE endpoint, so it holds the same line.
// A cloud control plane turns it on per tenant.
//
// The flag is read LIVE by the handlers rather than captured at boot: the
// routes are wired unconditionally and the gate is one predicate, so the
// setting hot-applies. Deleting content is a SEPARATE gate — enabling an
// additive feature must never silently enable a destructive one.
type UploadConfig struct {
	Enabled bool `yaml:"enabled,omitempty"`

	// MaxFileBytes, MaxSessionFiles, MinFreeBytes, SessionTTLSeconds and
	// ChunkBytes all resolve to internal/upload's defaults at zero AND at a
	// negative value — a -1 typed hoping to disable a cap must not yield an
	// unbounded one.
	MaxFileBytes      int64 `yaml:"maxFileBytes,omitempty"`
	MaxSessionFiles   int   `yaml:"maxSessionFiles,omitempty"`
	MinFreeBytes      int64 `yaml:"minFreeBytes,omitempty"`
	SessionTTLSeconds int   `yaml:"sessionTtlSeconds,omitempty"`
	ChunkBytes        int64 `yaml:"chunkBytes,omitempty"`

	// StagingDir is the folder uploads are prepared in until they are whole,
	// for a library on a network share, a slow disk or a mounted object store
	// (backlog B1946). Empty, the default, prepares them in a hidden folder
	// inside each library root, and a commit is a rename. With a folder named
	// here a commit copies each file to a temporary name in its root, compares
	// the hash of what it wrote with the upload's, syncs the copy, and renames
	// that into place (internal/upload), so it waits for the copy. Nothing is
	// read back from the library's disk. Read at startup only: serve refuses
	// to start with one it cannot use (CheckUploadStagingDir,
	// upload.PrepareStaging).
	StagingDir string `yaml:"stagingDir,omitempty"`

	// LibraryLimitFile names a file with one number in it, the bytes the
	// library may hold, for a host who runs the bridge for somebody else
	// (backlog B2004). An upload that would take the library over it is
	// refused (internal/upload, limit.go, which says what counts). The file is
	// read anew for each such question, and one that is missing or holds
	// anything else pauses the uploads that add bytes: it is no reason for
	// serve not to start. Empty, the default, sets no limit. The setting is
	// read at startup only, and no console page or API shows or writes it.
	LibraryLimitFile string `yaml:"libraryLimitFile,omitempty"`

	// Receiver lets another bridge copy music into this one's first library
	// root, over the API, with a token that can only add music (backlog
	// B2023; internal/api, uploads.go). It stands apart from Enabled, which is
	// the console's: either may be on without the other. The zero value is off,
	// for the reason Enabled's is. The setting is read at startup only, so a
	// change takes a restart, and no console page or API shows or writes it. A
	// demo bridge receives nothing whatever it says.
	Receiver bool `yaml:"receiver,omitempty"`

	// ReceiverProofFile names the document in which another program lists the
	// files the storage behind the library has shown it, for a first library
	// root that is a mount of remote storage, where a synced file is not a
	// stored one yet (backlog B2023; internal/upload, receiver_proof.go). With
	// it the receiver brings a file in by a claim and a plain rename, answers
	// `received`, and says `stored` on that document's word alone; this bridge
	// must be the only writer there, and StagingDir must be set. Absolute, never
	// resolved beside the config file. Empty, the default, changes nothing. Read
	// at startup only, with Receiver on and on no demo (CheckUploadReceiverProof),
	// and no console page or API shows or writes it.
	ReceiverProofFile string `yaml:"receiverProofFile,omitempty"`

	// ReceiverMaxBacklogBytes is how much may wait for that document before the
	// receiver asks its senders to wait as well: 0 and anything below it are
	// internal/upload's default, 20 GiB. It means nothing without
	// ReceiverProofFile, and is read, shown and written as that one is.
	ReceiverMaxBacklogBytes int64 `yaml:"receiverMaxBacklogBytes,omitempty"`
}

// AtlasConfig governs the optional rich-tier Atlas metadata integration
// (Phase 2). When Enabled, the bridge accepts metadata pushed by the
// closed-source iOS app via POST /v1/atlas-ingest (the app holds the Atlas
// read:bridge credential; the open-source bridge never does) and serves it
// back via GET /v1/atlas-meta/{release,artist}/{mbid} to all the user's
// devices. Disabled by default; restart-required (the endpoints + the
// `atlasEnrichment` health flag are wired once at `bridge serve` startup).
//
// Distinct from the `enrich` block: that points the artwork / MusicBrainz
// clients at an Atlas mirror (where cover art + MBIDs come from); `atlas`
// is the rich-tier ingest/meta surface (bios, descriptions, genres).
type AtlasConfig struct {
	// Enabled is the master toggle. Default false.
	Enabled bool `yaml:"enabled,omitempty"`
	// MetaTTLHours is the freshness window the bridge advertises for cached
	// metadata (as `ttlSeconds` in the /v1/atlas-meta response). The iOS app
	// re-fetches from Atlas + re-ingests once a cached entity is older than
	// this. Zero defaults to DefaultAtlasMetaTTLHours (720 h = 30 days).
	MetaTTLHours int `yaml:"metaTtlHours,omitempty"`
	// HarvestEnabled turns on the Phase-H bridge-driven bulk harvest: the bridge
	// accepts an iOS-provisioned bulk_harvest credential (POST
	// /v1/atlas-harvest/credential), submits the library's artist GIDs to Atlas,
	// and delta-syncs the harvested bios into the artist_atlas overlay. Default
	// false; the feature stays dormant until a credential is provisioned.
	HarvestEnabled bool `yaml:"harvestEnabled,omitempty"`
	// HarvestBaseURL pins the Atlas host POST /v1/atlas-harvest/credential
	// will accept. Empty (the default) means unpinned.
	//
	// **A demo bridge that enables harvest MUST set this.** The credential
	// body carries `atlasBaseUrl`, and the harvest client then dials it for
	// both submit and fetch — so an unpinned endpoint lets whoever can reach
	// it point the bridge's harvest pull at a host of their choosing, and the
	// bios it returns land in `artist_atlas` and are served to every client
	// by GET /v1/atlas-meta (with an attacker-chosen `SourceURL` that the app
	// renders as a "Read more on …" link). On a demo bridge the bearer is
	// public by construction — the static `demo.tokenSHA256` ships inside
	// every installed app — so "authenticated" is not a barrier there. That
	// is the same content-injection `refuseAtlasIngestInDemoMode` blocks on
	// /v1/atlas-ingest; the sibling comment there reasoned about the TOKEN
	// (a bogus one just fails the harvest) and not about the base URL, which
	// travels in the same request. Found in the 2026-08-19 bug review.
	//
	// Unpinned is still permitted on a NON-demo bridge: there the bearer set
	// is the operator's own paired devices, which is the trust model the rest
	// of the device→bridge write surface already assumes.
	//
	// **That reasoning bounded the risk at CONTENT INJECTION, and the bound
	// was wrong.** Until the 2026-09-23 fix the harvest results page also
	// chose the MBID that became the leading component of
	// ArtworkCachePath's filepath.Join — a write of up to MaxCoverArtBytes
	// and two os.Remove calls at an upstream-chosen path, with MkdirAll
	// creating the way there. That is closed at three layers now (shape at
	// ingest and at the sink, containment in the write primitive, an
	// image-signature check on the body), so the paragraph above is true
	// again as written. It is left standing WITH this note rather than
	// rewritten, because the lesson is that an accepted-residual argument
	// is only as good as its enumeration of what the untrusted value can
	// reach — and this one enumerated the bios and missed the filesystem.
	// Pinning remains the stronger posture for any bridge with harvest on.
	//
	// Compared verbatim against the handler's canonical `scheme://host` form,
	// so a trailing slash or a `https://host/` spelling still matches.
	// Validated at load as a plain https base URL — the same shape the
	// handler enforces on the wire value.
	//
	// The host is where each request of the harvest begins. A redirect that
	// stays on https is followed, to another host as well, and the token goes
	// along only to the same host and its subdomains. One that leaves https is
	// not followed: that request fails, and is made again as after any other
	// failure.
	HarvestBaseURL string `yaml:"harvestBaseUrl,omitempty"`
	// LyricsEnabled turns on the network lyrics tier: for tracks with no
	// embedded or sidecar lyrics, the bridge resolves a recording MBID through
	// Atlas and stores the plain and synced documents Atlas relays from LRCLIB.
	//
	// Default FALSE, and deliberately so. Turning it on starts a recurring
	// outbound sweep the operator did not have before — 9,454 addressable
	// tracks on the library this was measured against — and each stored
	// document strict-advances `indexed_at`, so it is also a delta every
	// paired device syncs. A feature with those two properties does not switch
	// itself on at upgrade.
	//
	// Rides the harvest credential, so it is inert unless HarvestEnabled is on
	// and a credential has been provisioned.
	LyricsEnabled bool `yaml:"lyricsEnabled,omitempty"`
}

// baseURLNamesNoHostWarning is what Normalize logs for a configured base URL
// that baseurl.NamesHost refuses.
const baseURLNamesNoHostWarning = "base URL names a port and no host, which reaches this machine; " +
	"write the host (localhost for this machine)"

// urlOriginForLog renders a configured URL for a log line or an error as its
// scheme and host alone (`http://:5000`), or "" when it does not parse or has
// no host part. The rest of a URL can carry a credential the journal must
// not: its userinfo (`user:password@`, or a token written as the user name,
// which url.URL.Redacted keeps whole), its query (`?apikey=`) and its
// fragment. The scheme and host are what a warning or a refusal about a URL
// here is about. normalizeBaseURL accepts userinfo, so
// `http://user:password@:5000` reached the log whole until review round 1 on
// #1074.
//
// A URL with no host part renders as "", scheme and all (backlog B54): a
// value written without a scheme, `user:password@host`, parses with the USER
// NAME as its scheme (a token written as one, too, lowercased), and a scheme
// followed by nothing that names a host is not worth naming anyway.
func urlOriginForLog(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return ""
	}
	return (&url.URL{Scheme: u.Scheme, Host: u.Host}).String()
}

// urlFieldForLog names a configured URL in a warning or an error: its field,
// then its scheme and host in parentheses when it has a host part
// (`enrich.musicbrainzBaseURL (ftp://mirror.example)`), never the value
// (urlOriginForLog says why). The one way this package names a URL it
// refuses, prunes or repairs.
func urlFieldForLog(field, raw string) string {
	if o := urlOriginForLog(raw); o != "" {
		return field + " (" + o + ")"
	}
	return field
}

// LyricsTierActive is the ONE definition of whether the network lyrics tier
// should be doing anything.
//
// It exists because the two halves of `lyricsEnabled` disagreed. The sweeper's
// sink was wired once at boot, inside `if cfg.Atlas.LyricsEnabled`, while
// `/api/jobs` read the flag live from the config holder. That was invisible
// while the only way to change the value was a restart — and the moment the
// field became patchable, one authenticated save would have made the card
// report `enabled: true` with nothing sweeping: "the page says Saved, nothing
// happened."
//
// Resolved toward LIVE, so enabling a default-off opt-in tier costs no restart:
// the sink is now wired unconditionally and the sweep consults this per tick,
// which is the "always construct, never stop" shape the job pools use. The rule
// that comes with it is that EVERY reader converts in the same commit — PR #781
// left the write paths behind and that cost #852 and #878 — so the sweeper and
// the console both call this rather than each spelling the conjunction out.
//
// All three terms are load-bearing: the tier rides the harvest credential, and
// harvest only writes anything that is served when Atlas enrichment is on.
func (a AtlasConfig) LyricsTierActive() bool {
	return a.Enabled && a.HarvestEnabled && a.LyricsEnabled
}

// CanonicalHarvestBaseURL is the configured pin in canonical form, or "" when
// unset/invalid (= unpinned). Shares baseurl.CanonicalHTTPS with the handler
// and the harvest state store: both sides of the pin must go through one
// reduction, or a correct pin fails closed.
func (a AtlasConfig) CanonicalHarvestBaseURL() string {
	return baseurl.CanonicalHTTPS(a.HarvestBaseURL)
}

// DefaultAtlasMetaTTLHours is the metadata freshness window applied when
// AtlasConfig.MetaTTLHours is unset (30 days — editorial metadata is slow-
// moving, so re-fetches are rare).
const DefaultAtlasMetaTTLHours = 720

// EffectiveMetaTTL resolves the metadata freshness window. A non-positive
// MetaTTLHours falls back to DefaultAtlasMetaTTLHours.
func (a AtlasConfig) EffectiveMetaTTL() time.Duration {
	h := a.MetaTTLHours
	if h <= 0 {
		h = DefaultAtlasMetaTTLHours
	}
	return time.Duration(h) * time.Hour
}

// ArtworkConfig governs the on-disk artwork cache at <dataDir>/artwork/ —
// the shared directory where the scanner writes local- embedded/folder art,
// the enricher writes MusicBrainz / Cover Art Archive / iTunes covers, and
// (Atlas Phase 2) premium hi-res covers land. Distinct from `enrich` /
// `atlas`, which decide WHERE artwork is fetched from; this block bounds how
// much of it is kept on disk.
type ArtworkConfig struct {
	// CacheMaxBytes caps the total on-disk size of the artwork cache. When
	// the cache exceeds this, a periodic background sweeper evicts, least
	// recently modified first, the files no track uses until it is back
	// under the cap: covers and artist portraits no track row names, the
	// console's thumbnails (which it derives again on demand), and strays.
	// It never evicts a cover or a portrait a track row names, which would
	// not be fetched again, nor a file written in the last ten minutes, so
	// when the covers the library uses are more than the cap the cache stays
	// over it and the bridge logs a WARN saying so (backlog B84). Zero (the
	// default) means unbounded — no eviction, the historical behaviour. A
	// library's covers are naturally bounded (one per album, a few sizes) so
	// a cap is rarely needed; it becomes advisable once premium hi-res
	// (1200px) covers are enabled, where whole-library covers can fill a
	// small host disk. A negative value is rejected by Validate. Read at
	// start-up: a change takes a restart. With a cap the console makes no
	// smaller album cover ahead, which could push out one people look at.
	CacheMaxBytes int64 `yaml:"cacheMaxBytes,omitempty"`
}

// IntegrityConfig controls the proactive consistency watchers
// — today just the upscale-variant sweep. The library-scanner's
// own scheduling lives at the top-level `scanIntervalSec` for
// back-compat with v1.0 deploys; this block exists so future
// orthogonal integrity surfaces (artwork-cache reconcile, sidecar
// freshness re-validate) can join the same YAML node without
// scattering top-level fields.
type IntegrityConfig struct {
	// VariantSweepIntervalSec controls how often the
	// integrity.VariantWatcher walks `track_variants` and
	// stat()s each sidecar to detect external deletions.
	// Default 3600 s (1 h). Explicit zero disables the
	// watcher entirely — operators on minimal deploys who
	// run `bridge upscale --gc` manually opt out via this
	// knob.
	//
	// Pointer-typed so applyDefaults can distinguish
	// "missing field, use default" from "explicit zero,
	// disable". Same pattern LimitsConfig.RequestsPerMinute
	// uses for the same reason. Always read via
	// Config.VariantSweepInterval() below — never
	// dereference directly.
	//
	// Pair with the reactive serve-side cleanup in
	// internal/api.serveVariant: that path closes the
	// active-playback case the moment a client requests a
	// missing sidecar. The watcher catches the
	// not-currently-playing case at most VariantSweepInterval
	// later. Both publish the same `upscale.deleted` SSE
	// event so iOS reconciliation is uniform.
	VariantSweepIntervalSec *int `yaml:"variantSweepIntervalSec,omitempty"`

	// OrphanSidecarSweepIntervalSec controls how often the
	// integrity.OrphanSidecarSweeper walks the variants directory
	// (`upscale.variantsDir`, default `<dataDir>/transcoded/`) for
	// `.flac` sidecar files that have no matching `track_variants` row
	// and unlinks them. The forward-sweep half of what the operator-
	// triggered `bridge upscale --gc` does today; the existing
	// VariantWatcher above handles the reverse half (DB rows whose
	// sidecar file no longer exists).
	//
	// **Default zero (disabled)** — opt-in feature. Operators on
	// minimal deploys or low-disk-pressure libraries can keep running
	// `--gc` manually; operators on libraries that churn variants
	// (frequent rip / re-tag passes that delete + re-add tracks under
	// the SAME relative path but produce different `track_variants.id`
	// rows) opt in via a non-zero value here.
	//
	// **Each tick decides as `--gc` does, and unlinks a chunk**: it
	// walks the whole tree read-only (128 ms per 100k files, warm, on
	// the dev Mac), refuses a mass orphaning with no override (the
	// VariantSweepMaxDeletePercent threshold below, via
	// integrity.MassOrphanRefusal), and otherwise unlinks at most
	// `gcChunkSize` (5,000, in the integrity package) orphans. Until
	// 2026-09-28 the chunk bounded the WALK instead, with a cursor
	// across ticks, which is why this sweep could not see a lost index.
	//
	// **Snapshot semantics**: each tick lists `track_variants` BEFORE
	// the filesystem walk (a plain SELECT, which WAL gives a
	// consistent snapshot) so a concurrent `UpsertVariant` writer
	// can't produce a false-positive orphan, and files modified within
	// a 10-minute grace of the tick's start are never unlinked (a
	// sidecar lands on disk before its row commits).
	//
	// Pointer-typed to distinguish "missing field → use default
	// (disabled)" from "explicit zero → also disabled" — kept
	// symmetric with VariantSweepIntervalSec above even though they
	// resolve to the same behaviour here, so a future migration that
	// flips the default doesn't silently change operator-zeroed
	// configs.
	//
	// Always read via Config.OrphanSidecarSweepInterval() below.
	OrphanSidecarSweepIntervalSec *int `yaml:"orphanSidecarSweepIntervalSec,omitempty"`

	// VariantSweepMaxDeletePercent caps how much of `track_variants`
	// one integrity sweep may delete while the variants directory
	// still holds sidecar files. Default 20. A sweep that would reap
	// more than this share of the catalog — after first adopting every
	// row whose file sits at its canonical place under the CURRENT
	// directory — is refused instead of applied, with a WARN when a
	// streak of refused sweeps starts and once a day while it lasts
	// (the watcher's log latch, since 2026-09-29), because
	// that shape is a relocation in progress (a copy still running, a
	// tree in a layout the probe does not recognise), not a library
	// whose sidecars were individually deleted. `bridge upscale --gc
	// --allow-mass-delete` is the way past it once the operator has
	// looked.
	//
	// Field report 2026-09-20: a `bridge.db` copied between hosts with
	// the variants dir at a new path made every row's recorded path
	// ENOENT at first boot; the sweep deleted all 10,248 rows without
	// a log line, and the auto-optimize sweeper then re-rendered 200
	// byte-identical sidecars before it was caught.
	//
	// 100 disables the guard (every sweep deletes what it finds
	// missing); 0 refuses any mass deletion while sidecars remain. A
	// sweep that would delete fewer than ten rows is never refused —
	// the guard is for the whole-tree move, not the odd deleted file.
	//
	// The same number bounds the FILE side (integrity.MassOrphanRefusal,
	// #940): `bridge upscale --gc` refuses to unlink more than this share
	// of the files in the variants directory when there are also more
	// unreferenced files than rows (`--allow-mass-orphans` passes it),
	// and since 2026-09-28 the background orphan sweep above does too,
	// with no way past it. 100 disables that guard as well, and with it
	// the refusal of a walk that could not list part of the tree
	// (integrity.PartialWalkRefusal), which exists only to protect it.
	// Pointer-typed like its siblings; read via
	// Config.VariantSweepMaxDeletePercent(). Config-file / env only, as
	// the two intervals above are: none of the integrity knobs are on
	// the settings page.
	VariantSweepMaxDeletePercent *int `yaml:"variantSweepMaxDeletePercent,omitempty"`
}

// ScannerConfig controls the library scanner's resilience knobs.
//
// DeleteAfterMissingScans is the consecutive-missing-scan grace period
// before a row is deleted. The scanner increments per-row
// `missing_count` on every pass where the row is in the before-snapshot
// but NOT in the seen-set AND not under an errorSubtree. Rows reach
// the threshold only after that many CLEAN scans (no surfaced error)
// all failed to see them — defending against silent-empty-enumeration
// modes on network mounts (SMB re-auth flap, NFS brownout, libsmb2
// timeout returning an empty Readdir) that errorSubtrees can't catch
// because no error fired.
//
// Default is 3. Minimum is 1 (preserves the pre-resilience immediate-
// delete behaviour — useful for local-disk-only deployments where the
// failure modes don't apply). Maximum isn't enforced but values > 10
// only make sense in heavily flaky-mount environments; the trade-off
// is that a user-deleted track lingers in search until the threshold
// expires.
type ScannerConfig struct {
	DeleteAfterMissingScans int `yaml:"deleteAfterMissingScans,omitempty"`
}

// RetentionConfig bounds the two tables that grow without one:
// playback history and device registrations.
//
// Both knobs default to OFF (0 = keep forever). The reason is not that
// growth is fine — it is that neither table is large today (~18k history
// rows a year for a heavy listener, one registration per paired device),
// so the real gap was that there was no bound available and no way to see
// the size. The Diagnostics page now shows both counts; an operator who
// looks and decides "off" has made a decision rather than inherited one.
//
// Orphaned device registrations — rows bound to a revoked auth token —
// are reaped unconditionally and are NOT covered by these knobs. That is
// garbage collection, not policy: such a row can never be used again.
type RetentionConfig struct {
	// PlaybackHistoryDays deletes playback events older than N days.
	//
	// **0 (the default) keeps everything, and that is the recommended
	// setting.** Any non-zero value degrades the "Forgotten Favourites"
	// smart mix, which selects tracks played a lot and NOT RECENTLY and
	// therefore has no lower time bound at all — a track played twenty
	// times two years ago and never since is precisely what it exists to
	// surface, and a retention window deletes the evidence.
	//
	// Validation REFUSES 1-89 rather than clamping. The bounded smart-mix
	// windows run to 90 days (HourWindow, SessionWindow, DeepCutsCutoff),
	// so a 30-day retention would silently gut the time-of-day and
	// session families. A value that quietly does something other than
	// what it says is worse than a refusal.
	PlaybackHistoryDays int `yaml:"playbackHistoryDays,omitempty"`

	// DeviceRegistrationDays deletes registrations whose last-seen stamp
	// is older than N days. 0 (the default) keeps them.
	//
	// This is the POLICY half only — a device that has not synced in a
	// year may simply be in a drawer. Registrations bound to a revoked
	// token are reaped regardless of this setting.
	DeviceRegistrationDays int `yaml:"deviceRegistrationDays,omitempty"`
}

// MinPlaybackHistoryRetentionDays is the floor for a NON-ZERO
// retention.playbackHistoryDays. It equals the longest bounded window any
// smart-mix family reads (90 days: HourWindow / SessionWindow /
// DeepCutsCutoff). Below it, those families silently lose data they need,
// which is why validation refuses rather than clamps.
const MinPlaybackHistoryRetentionDays = 90

// MaxRetentionDays is the CEILING for either retention window, and it
// exists because the arithmetic downstream overflows.
//
// `cmd/bridge/retention_sweeper.go` turns a window into a cutoff with
// `time.Now().AddDate(0, 0, -days).UnixNano()`, and Go documents
// `UnixNano` as undefined outside 1678-2262. Past ~127,455 days (~349
// years) the value wraps, and it wraps in BOTH directions: some day
// counts land negative, which is harmless because the reaps' own
// `beforeNS <= 0` no-op catches them, and some land as a huge POSITIVE
// number greater than now -- at which point
// `DELETE ... WHERE started_at < ?` matches EVERY ROW IN THE TABLE.
// Sweeping days over [1, 400000], 145,092 values do exactly that.
//
// The dangerous inputs are not exotic. Measured: 200000, 365000, 999999
// and 1000000 all wipe the table. `999999` is the canonical "effectively
// infinite" placeholder -- precisely what an operator hedging "set it
// very high so it never actually deletes anything" reaches for, and they
// get the opposite, silently, with the log line reporting success.
//
// 100 years is far past any real retention policy and far inside the
// representable range. REFUSED rather than clamped, for the same reason
// the floor above it is: a value that quietly does something other than
// what it says is worse than an error at load.
//
// One thing the ceiling does NOT promise, because it does not need to:
// a window longer than about 56 years reaches back past 1970, so the
// cutoff is a NEGATIVE UnixNano and the reaps' `beforeNS <= 0` no-op
// turns it into "delete nothing". That is the honest answer for a window
// longer than the bridge has existed. The property that matters is only
// that no accepted value produces a cutoff at or after NOW, and
// TestNoAcceptedWindowProducesAFutureCutoff sweeps the entire accepted
// range to prove it.
const MaxRetentionDays = 36500

// LimitsConfig groups operator-facing throttle knobs. Today: just the
// /v1/manifest rate limit. Lives at the top of the YAML so future
// per-endpoint or per-resource limits can join the same block instead
// of scattering across the config surface.
type LimitsConfig struct {
	Manifest ManifestLimitsConfig `yaml:"manifest,omitempty"`
	Write    WriteLimitsConfig    `yaml:"write,omitempty"`
	Search   SearchLimitsConfig   `yaml:"search,omitempty"`
}

// SearchLimitsConfig controls the per-token-ID token bucket applied to
// GET /v1/search — the one route a client calls per keystroke.
//
// Same pointer-typed shape as its siblings, for the same reason: an
// explicit `0` is the documented opt-out and must not collapse with a
// missing field.
type SearchLimitsConfig struct {
	RequestsPerMinute *int `yaml:"requestsPerMinute,omitempty"`
	Burst             *int `yaml:"burst,omitempty"`
}

// EffectiveRPM returns the configured requests-per-minute; nil means the
// default, an explicit zero is preserved and disables the limiter.
func (m SearchLimitsConfig) EffectiveRPM() int {
	if m.RequestsPerMinute == nil {
		return DefaultSearchRequestsPerMinute
	}
	return *m.RequestsPerMinute
}

// EffectiveBurst returns the configured burst; nil means the default.
func (m SearchLimitsConfig) EffectiveBurst() int {
	if m.Burst == nil {
		return DefaultSearchBurst
	}
	return *m.Burst
}

// WriteLimitsConfig controls the per-token-ID token bucket applied to
// every MUTATING /v1 route — playlist and favorites writes, the history
// batch, the upscale submit/cancel/delete family, the Atlas ingest.
//
// Same pointer-typed shape as ManifestLimitsConfig, for the same reason:
// an explicit `0` is the documented opt-out and MUST NOT be collapsed
// with a missing field. Always read via EffectiveRPM / EffectiveBurst.
type WriteLimitsConfig struct {
	RequestsPerMinute *int `yaml:"requestsPerMinute,omitempty"`
	Burst             *int `yaml:"burst,omitempty"`
}

// EffectiveRPM returns the configured requests-per-minute; nil means the
// default, an explicit zero is preserved and disables the limiter.
func (m WriteLimitsConfig) EffectiveRPM() int {
	if m.RequestsPerMinute == nil {
		return DefaultWriteRequestsPerMinute
	}
	return *m.RequestsPerMinute
}

// EffectiveBurst returns the configured burst; nil means the default.
func (m WriteLimitsConfig) EffectiveBurst() int {
	if m.Burst == nil {
		return DefaultWriteBurst
	}
	return *m.Burst
}

// ManifestLimitsConfig controls the per-token-ID token bucket applied
// to /v1/manifest. See internal/api.manifestRateLimiter for the
// runtime shape.
//
// Pointer-typed RequestsPerMinute / Burst preserve the operator's
// intent across the (missing-field) vs (explicit-zero) distinction
// Go's bare `int` collapses. The documented opt-out path is
// `limits.manifest.requestsPerMinute: 0` — explicit zero MUST disable
// the limiter, while a missing field MUST pick up the default. Without
// the pointer, applyDefaults can't tell those apart and silently
// overrides operator-supplied zeros (Gemini HIGH + Greptile P1 on
// PR #194). Same shape as Backup.IntervalHours uses for the same
// reason. Always read via EffectiveRPM / EffectiveBurst below — never
// dereference the pointer fields directly.
type ManifestLimitsConfig struct {
	RequestsPerMinute *int `yaml:"requestsPerMinute,omitempty"`
	Burst             *int `yaml:"burst,omitempty"`
}

// EffectiveRPM returns the configured requests-per-minute. A missing
// field (pointer == nil) returns the default; an explicit zero is
// preserved verbatim — the limiter's constructor maps zero to "no
// budget" so callers fall open. That's the documented opt-out path.
func (m ManifestLimitsConfig) EffectiveRPM() int {
	if m.RequestsPerMinute == nil {
		return DefaultManifestRequestsPerMinute
	}
	return *m.RequestsPerMinute
}

// EffectiveBurst returns the configured burst capacity. A missing
// field returns the default. An explicit zero / negative gets clamped
// to 1 by the limiter constructor — burst=0 in the rate package means
// "deny everything", which would lock out legitimate clients on a
// config typo. Operators opt out of the limiter via RequestsPerMinute=0,
// not via Burst.
func (m ManifestLimitsConfig) EffectiveBurst() int {
	if m.Burst == nil {
		return DefaultManifestBurst
	}
	return *m.Burst
}

// TailscaleConfig selects how the bridge integrates with Tailscale.
// `cli` (default) preserves the historical CLI-shell-out flow:
// `tailscale status` for endpoint detection + `tailscale cert` for
// LE-on-magic-DNS cert minting. The CLI path requires the operator's
// host to have `tailscaled` running and `tailscale` in $PATH, and
// ships LE cert/key files to disk for the SNI cert switcher to read.
//
// `tsnet` makes the bridge its own tailnet node via the embedded
// `tailscale.com/tsnet` library — no external daemon needed, no
// on-disk LE cert dance (tsnet's ListenTLS terminates LE in-process).
// State (machine identity + control-plane keys) persists under
// `<dataDir>/tailscale/`. First-time auth uses an interactive
// browser flow; subsequent boots load persisted state. Headless
// deploys can pre-seed the state by setting AuthKey or the
// TS_AUTHKEY environment variable.
//
// `disabled` skips both — useful for LAN-only deployments where the
// operator doesn't want tailscale code paths exercised.
//
// Default is `cli` to preserve back-compat. Operators opt into
// `tsnet` per-device; the default may be flipped in a future release
// after the tsnet path soaks.
type TailscaleConfig struct {
	// Mode selects the integration: "cli" (default), "tsnet", or
	// "disabled". Empty value falls back to "cli" at load time.
	Mode string `yaml:"mode,omitempty"`

	// AuthKey is the Tailscale auth key used by tsnet on first run.
	//
	// Precedence (matches Tailscale's standard idiom):
	//   1. TS_AUTHKEY environment variable (preferred — keeps
	//      secrets out of yaml on disk)
	//   2. This field (fallback for ops who can't set env vars)
	//   3. Empty → triggers interactive OAuth (`bridge tsnet auth`
	//      prints an AuthURL the operator visits in a browser)
	//
	// Unused once tsnet has persisted state.
	AuthKey string `yaml:"authKey,omitempty"`

	// Hostname is the name the embedded node (tsnet mode) registers with
	// and keeps, its MagicDNS name's first label. Empty (backlog B749): a
	// node registered in <dataDir>/tailscale keeps the name its saved
	// profile carries, so neither an upgrade nor a library rename renames
	// it (a rename can change its MagicDNS name and its certificate's,
	// which paired apps hold); a new node is "1-bit-bridge", which
	// Tailscale suffixes where another node has it; and a saved state that
	// cannot be read keeps the library name earlier versions used, with a
	// line at the start saying so. Never derived from the library, the
	// host, its user or a path for a new node. After `bridge tsnet logout`
	// the next node is new. A backup does not carry <dataDir>/tailscale: a
	// restore leaves the node on that box as it was, and on a box without
	// that state the node is new.
	Hostname string `yaml:"hostname,omitempty"`

	// UploadDiagnosticLogs lets the embedded node (tsnet mode) upload
	// Tailscale's diagnostic logs to Tailscale (log.tailscale.com). Absent
	// or false, the default: before the node is built the bridge sets
	// TS_NO_LOGS_NO_SUPPORT=true for its process, so the node uploads no
	// diagnostic logs and no network flow logs, and tells Tailscale's
	// coordination server it runs that way. In tsnet mode the node still
	// talks to Tailscale's coordination server (its name, keys and a
	// description of the host, as every Tailscale client does), to
	// Tailscale's DERP relays and their STUN probes, and, once it serves
	// HTTPS, to Let's Encrypt for its *.ts.net certificate. True leaves the
	// environment the bridge inherited as it
	// is: TS_NO_LOGS_NO_SUPPORT=true there still keeps the uploads off,
	// and false there never turns them on without this key. A tailnet
	// that requires the logs refuses a node that does not upload them,
	// and the bridge then says what to change. The node reads it when it
	// is built, and once a node has run with it off the process keeps the
	// uploads off until it exits, so a change takes a restart of the
	// bridge's process (the menu's Start now, and the start bridge init
	// offers, run serve in their own). So does a stop that gave up on a
	// node whose start had not returned while this was true: no new upload
	// starts after it (backlog B830). Never turned on by the bridge itself.
	UploadDiagnosticLogs bool `yaml:"uploadDiagnosticLogs,omitempty"`
}

// TailscaleMode is the typed representation of TailscaleConfig.Mode.
type TailscaleMode string

const (
	TailscaleModeCLI      TailscaleMode = "cli"
	TailscaleModeTsnet    TailscaleMode = "tsnet"
	TailscaleModeDisabled TailscaleMode = "disabled"
)

// EffectiveMode resolves the configured mode, applying the "cli"
// default for empty values. Returns one of the three known modes
// or an error when the yaml carries something unrecognised — the
// safer shape than silently falling through to the default on a
// typo (e.g. `mode: tnset` would otherwise look like it worked).
//
// Tolerant of leading/trailing whitespace and case differences in
// the YAML value — hand-edited config files frequently pick up
// trailing spaces after a merge / format-on-save, and the
// resulting "unknown value" error trapped operators who couldn't
// see the invisible character. The error names the field and the
// words it takes, never the value: what is refused here can be a
// secret pasted onto the wrong line, and the refusal reaches the
// journal (B505's round 3; it quoted the value until then).
func (t TailscaleConfig) EffectiveMode() (TailscaleMode, error) {
	mode := strings.ToLower(strings.TrimSpace(t.Mode))
	switch mode {
	case "", string(TailscaleModeCLI):
		return TailscaleModeCLI, nil
	case string(TailscaleModeTsnet):
		return TailscaleModeTsnet, nil
	case string(TailscaleModeDisabled):
		return TailscaleModeDisabled, nil
	}
	return "", errors.New("tailscale.mode: that value is not cli, tsnet or disabled")
}

// DeploymentConfig selects the overall deployment posture. `loopback`
// (default) preserves the historical single-operator-on-trusted-LAN
// shape: admin console is loopback-only with no auth (unless its operator
// also opens it on the home network with adminLANAddress, backlog B989,
// with no auth there either), mDNS advertises
// freely, Tailscale auto-pilot runs by default, the self-signed TLS
// cert is the pinning anchor for iOS clients.
//
// `public` opts into the public-VPS posture: admin console can bind
// non-loopback (auth-protected, see internal/adminauth — gated on
// this flag), mDNS suppressed by default, Tailscale defaults to
// disabled, the iOS pinning anchor shifts to a publicly-trusted LE
// cert minted via autocert on the operator's domain.
//
// The flip is deliberately coarse — a single posture switch rather
// than a cascade of independent knobs — and is RestartRequired (the
// admin bind address, TLS listener composition, and auto-pilot
// wiring all change shape; hot-applying mid-process is asking for
// incidents).
type DeploymentConfig struct {
	// Mode selects the posture: "loopback" (default) or "public".
	// Empty value falls back to "loopback" at load time.
	Mode string `yaml:"mode,omitempty"`

	// AdminTLSTerminatedByProxy lets operators run the bridge in
	// public mode behind a TLS-terminating reverse proxy (Caddy /
	// nginx) without having the bridge mint its own admin TLS cert.
	// When true: the admin listener serves plain HTTP on its bind
	// address (operator's responsibility to keep that bind on a
	// private interface or restrict it via firewall); session
	// cookies still carry Secure (so the operator's proxy MUST
	// front them with HTTPS — browsers refuse to send Secure
	// cookies over plain HTTP, surfacing a misconfigured setup as
	// a visible login failure rather than a silent leak). When
	// false (and Mode == public): the bridge wraps its admin
	// listener in tls.NewListener against the same Manager that
	// fronts the public API, so the admin console gets the LE
	// cert for the operator's domain SNI and a self-signed cert
	// for direct-IP / unknown SNI.
	AdminTLSTerminatedByProxy bool `yaml:"adminTLSTerminatedByProxy,omitempty"`

	// ManagedSettings names settings whose value is owned by an external
	// control plane rather than by whoever is looking at this bridge.
	//
	// It exists for the hosted product. There, several settings are not a
	// choice the tenant gets to make — the listener binds are the control
	// plane's, and DLNA and the filesystem watcher are meaningless on a
	// cloud host with no LAN and object storage underneath. Rendering
	// those as switches is worse than hiding them: a control the operator
	// cannot act on is a control that will eventually be flipped, do
	// nothing, and be reported as a bug.
	//
	// Entries are the settings' JSON field names as the admin API uses
	// them (`listenAddress`, `dlnaEnabled`, …). A managed field is hidden
	// by the console and REFUSED by the settings PATCH — refused, never
	// silently ignored, because "reports success and changes nothing" is
	// the one failure mode worse than an error.
	//
	// Empty (the default, and every self-hosted install) manages nothing
	// and changes no behaviour.
	ManagedSettings []string `yaml:"managedSettings,omitempty"`

	// ManagedControls names operator ACTIONS the control plane owns,
	// as ManagedSettings does for settings fields.
	//
	// The two lists exist separately because they answer different
	// questions. A managed setting is a value somebody else chose; a
	// managed control is a button that must not exist here at all —
	// "restart this process" is not a field, has no value, and cannot
	// be expressed as one.
	//
	// A managed control is hidden by the console AND refused by its
	// handler. The refusal is the half that matters: the console is a
	// convenience, not a boundary, and every one of these is a plain
	// authenticated POST that a session holder can send by hand.
	//
	// The names are ManagedControl* below. An unknown name is a no-op
	// and is REPORTED at startup rather than refused — see
	// UnknownManagedControls for why that direction.
	//
	// Empty (the default, and every self-hosted install) manages
	// nothing and changes no behaviour.
	ManagedControls []string `yaml:"managedControls,omitempty"`
}

// The managed-control names. Exported because the control plane writes
// them into a tenant's bridge.yaml and its tests pin these spellings —
// a string constant on both sides of a file is the only thing keeping
// the two repos agreeing.
const (
	// ManagedControlRestart covers POST /api/restart. Process
	// lifecycle belongs to whoever supervises the unit.
	ManagedControlRestart = "restart"

	// ManagedControlUpdates covers the three POST /api/updates/*
	// actions. Fleet-managed installs share one binary path, so an
	// install here is either a no-op, an obscure EROFS, or — on a
	// layout where it succeeded — a version move for every tenant on
	// the host, requested by one of them.
	ManagedControlUpdates = "updates"

	// ManagedControlRoots covers POST and DELETE /api/roots.
	//
	// This one is a containment boundary, not tidiness. The handler
	// accepts any absolute directory that exists — deliberately, for
	// a self-hosted operator pointing at a NAS mount — and the byte
	// routes then serve what is under it. On a shared host that is
	// every world-readable file on the box. What it does refuse (a folder
	// that is or holds an output folder, nests with another root through a
	// link or overlaps the uploads' folder) guards this bridge's own files,
	// not the host's.
	ManagedControlRoots = "roots"

	// ManagedControlVariantsDir covers POST /api/upscale/variants-dir,
	// which is the same "choose a directory outside my data" shape as
	// roots, on the write side.
	ManagedControlVariantsDir = "variantsDir"

	// ManagedControlBackups covers POST /api/backups — "Snapshot now".
	//
	// Not a containment question like the two above: a snapshot writes a
	// copy of this bridge's own database into its own data directory. It
	// is here because RESTORING one is a CLI command, so on a deployment
	// where the reader has no shell the button produces a file they
	// cannot use out of a quota they can fill, while the host's own
	// snapshots are the ones that would actually be restored from.
	ManagedControlBackups = "backups"
)

// managedControlSettings maps a managed CONTROL onto the settings FIELDS
// that reach the same effect through PATCH /api/settings.
//
// The controls are gated at the route table, which is where you go to ask
// what a session can do — but a route is not the only way to reach an
// action. `updateAutoInstall` is read LIVE by the updater's poll loop, and
// `AutoInstallOpts` / `AutoInstallRestart` are wired unconditionally, so
// setting it makes the bridge download a release, swap its own binary and
// call the graceful-shutdown closure: the version move ManagedControlUpdates
// exists to refuse, plus the process restart ManagedControlRestart exists to
// refuse, from a plain authenticated PATCH with no console affordance
// involved. `backupIntervalHours` and `backupKeep` fill the same quota
// ManagedControlBackups refuses, on a timer, without touching the button.
//
// Derived from the control rather than duplicated into managedSettings on
// purpose. The alternative — telling the control plane "also list these
// five in managedSettings" — makes correctness depend on a SECOND program
// getting a list right, which is exactly what putting the gate at the route
// table was chosen to avoid. Here the refusal comes from the same
// declaration the route gate reads, so the two cannot drift.
//
// updateAutoInstall appears under BOTH controls because it performs both
// halves; a bridge declaring either one alone still refuses it, which is
// the fail-closed direction. updateCheckEnabled, the update check's off
// switch (backlog B761), is the updates control's alone: whether the bridge
// asks GitHub and installs is the fleet's, and neither direction restarts
// anything (on rearms the cadence and asks nothing). roots and variantsDir
// imply nothing: neither has a settingsPatch field, so there is no second
// path to them.
//
// cloudCopyEnabled, whether this bridge copies music to its owner's library in
// 1-bit Cloud (backlog B2023), is the restart control's, though no PATCH has
// that field: it is read once, as serve starts, and a bridge whose restarts are
// somebody else's can be such a library itself, which would be copied into
// itself. What refuses it is the decision serve makes then (CloudCopyOffered),
// which goes by more than this. A managedSettings entry can name it too.
var managedControlSettings = map[string][]string{
	ManagedControlUpdates: {
		"updateAutoInstall",
		"updateCheckEnabled",
		"updateCheckIntervalHours",
		"updateQuietHours",
	},
	ManagedControlRestart: {
		"updateAutoInstall",
		"cloudCopyEnabled",
	},
	ManagedControlBackups: {
		"backupIntervalHours",
		"backupKeep",
	},
}

// SettingsImpliedByManagedControls returns every settings field this
// bridge's declared controls own, sorted and de-duplicated. Empty when
// nothing is managed, which is every self-hosted install.
func (d DeploymentConfig) SettingsImpliedByManagedControls() []string {
	var out []string
	for _, c := range d.ManagedControls {
		for _, f := range managedControlSettings[c] {
			if !slices.Contains(out, f) {
				out = append(out, f)
			}
		}
	}
	slices.Sort(out)
	return out
}

// managedSettingImplies maps a managed SETTING onto the settings it owns
// besides itself: a managedSettings entry naming the first makes each of
// the others the control plane's too, hidden by the console and refused by
// its route, with no second entry in the list.
//
// playerEnabled, whether the bridge's own player runs (the Player page's
// switch), owns playerOpenHome, whether the player is advertised on the LAN
// for the 1-bit app to cast to (output.player.openhome, the page's OpenHome
// switch, B612): the control plane that decides whether the player runs
// decides whether it is exposed. The other way round implies nothing, so a
// control plane can own the exposure alone and leave the player's switch to
// the operator.
//
// customEndpoints, the addresses an operator adds to the bridge's own, owns
// customEndpointsText, the same list as one text, an address a line, which is
// the form the console's Settings page sends: one setting under two names, and
// naming the list covers both. The other way round implies nothing either.
//
// Derived here, beside managedControlSettings, for the reason that map gives:
// the refusal comes from the declaration the control plane wrote, not from a
// second program getting a list right.
var managedSettingImplies = map[string][]string{
	"playerEnabled":   {"playerOpenHome"},
	"customEndpoints": {"customEndpointsText"},
}

// SettingsImpliedByManagedSettings returns every settings field this
// bridge's managed settings own besides themselves (managedSettingImplies),
// sorted and de-duplicated. Empty when no managed setting implies another.
func (d DeploymentConfig) SettingsImpliedByManagedSettings() []string {
	var out []string
	for _, s := range d.ManagedSettings {
		for _, f := range managedSettingImplies[s] {
			if !slices.Contains(out, f) {
				out = append(out, f)
			}
		}
	}
	slices.Sort(out)
	return out
}

// EffectiveManagedSettings is the union the console must be told about:
// the fields the operator named, plus the ones the declared controls own and
// the ones the named fields own (managedSettingImplies). Sorted,
// de-duplicated, and nil when nothing is managed so the wire field stays
// omitted on every self-hosted install.
//
// The console hides what this names and then drops it from the Save
// payload, so the widened refusal in managedFieldsIn never fires on an
// ordinary save. Reporting the narrow set here while refusing the wide one
// there is precisely the shape that produced the nineteen-name wall PR #877
// fixed — a field rendered, submitted, and the whole PATCH refused.
func (d DeploymentConfig) EffectiveManagedSettings() []string {
	implied := append(d.SettingsImpliedByManagedControls(), d.SettingsImpliedByManagedSettings()...)
	if len(d.ManagedSettings) == 0 && len(implied) == 0 {
		return nil
	}
	var out []string
	for _, f := range append(append([]string(nil), d.ManagedSettings...), implied...) {
		if !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	slices.Sort(out)
	return out
}

// IsManagedSettingOrImplied is IsManagedSetting widened by the controls and
// by the settings a managed setting owns (managedSettingImplies: a managed
// playerEnabled owns playerOpenHome). This is the predicate a settings
// WRITE path wants; IsManagedSetting alone answers the narrower "did the
// operator name this field", which is what the console's hide pass and the
// report want.
func (d DeploymentConfig) IsManagedSettingOrImplied(field string) bool {
	if d.IsManagedSetting(field) {
		return true
	}
	return slices.Contains(d.SettingsImpliedByManagedControls(), field) ||
		slices.Contains(d.SettingsImpliedByManagedSettings(), field)
}

// knownManagedControls is the closed set the current build understands.
var knownManagedControls = []string{
	ManagedControlRestart,
	ManagedControlUpdates,
	ManagedControlRoots,
	ManagedControlVariantsDir,
	ManagedControlBackups,
}

// KnownManagedControls returns the names this build understands, for the
// startup warning that names the unrecognised ones. A copy, so a caller
// cannot reorder the package's own list.
func KnownManagedControls() []string {
	return append([]string(nil), knownManagedControls...)
}

// IsManagedControl reports whether an operator action is control-plane
// owned on this bridge. Exact comparison, for the reason
// IsManagedSetting gives.
func (d DeploymentConfig) IsManagedControl(name string) bool {
	for _, m := range d.ManagedControls {
		if m == name {
			return true
		}
	}
	return false
}

// IsManaged reports whether somebody other than the reader operates
// this process.
//
// Keyed on ManagedControls rather than ManagedSettings, because the
// controls are the half that says a person is not the operator here: a
// self-hoster can plausibly pin a few settings from configuration
// management and still be the one holding the machine, but nobody takes
// their own restart button away.
//
// Used where the console would otherwise give advice that assumes a
// shell on the host — read the journal, run the installer, point a
// scraper at the loopback listener.
func (d DeploymentConfig) IsManaged() bool {
	return len(d.ManagedControls) > 0
}

// UnknownManagedControls returns the configured entries this build does
// not recognise, for a startup warning and init's refusal, each by its place
// in the list ("deployment.managedControls[2]").
//
// Tolerated rather than refused, because the two failure directions are
// not symmetric in the way they first look. Refusing an unknown name
// means a control plane that learns a new one before its fleet has
// been upgraded stops EVERY tenant on the host from booting — a config
// file written by another program is not a typo an operator is standing
// there to fix. Tolerating it means a misspelling (`restarts`) leaves
// the control live, which is the silently-permissive direction and the
// reason this returns the entries instead of swallowing them: a warning
// at startup is what turns a silent one into a visible one.
//
// By its place, never by what it holds: a name this build knows is one of
// a fixed set, but an entry that is not one can hold anything, a password
// pasted onto the list's line included, and the warning reaches the journal
// (B505's round 4; it was the entry as written until then).
func (d DeploymentConfig) UnknownManagedControls() []string {
	var out []string
	for i, m := range d.ManagedControls {
		if !slices.Contains(knownManagedControls, m) {
			out = append(out, fmt.Sprintf("deployment.managedControls[%d]", i))
		}
	}
	return out
}

// IsManagedSetting reports whether a settings field is control-plane
// owned on this bridge. Comparison is exact: these are wire field names,
// not operator prose, and a fold-insensitive match would let a typo in
// bridge.yaml silently manage a field nobody meant to lock.
func (d DeploymentConfig) IsManagedSetting(field string) bool {
	for _, m := range d.ManagedSettings {
		if m == field {
			return true
		}
	}
	return false
}

// DeploymentMode is the typed representation of DeploymentConfig.Mode.
type DeploymentMode string

const (
	DeploymentModeLoopback DeploymentMode = "loopback"
	DeploymentModePublic   DeploymentMode = "public"
)

// EffectiveMode resolves the configured posture, applying the
// "loopback" default for empty values. Returns one of the two known
// modes or an error when the yaml carries something unrecognised —
// surfaces the typo at config-load time rather than as silent
// loopback-fallback that masks public-mode intent.
//
// Tolerant of leading/trailing whitespace and case differences in
// the YAML value, and quoting no value in its error (mirrors
// TailscaleConfig.EffectiveMode).
func (d DeploymentConfig) EffectiveMode() (DeploymentMode, error) {
	mode := strings.ToLower(strings.TrimSpace(d.Mode))
	switch mode {
	case "", string(DeploymentModeLoopback):
		return DeploymentModeLoopback, nil
	case string(DeploymentModePublic):
		return DeploymentModePublic, nil
	}
	return "", errors.New("deployment.mode: that value is not loopback or public")
}

// AutocertConfig wires native Let's Encrypt provisioning via
// `golang.org/x/crypto/acme/autocert` (TLS-ALPN-01 challenge on the
// same listener as the public API). When enabled in public mode, the
// bridge auto-mints + auto-renews an LE cert for `Domain` and serves
// it on matching SNI through the same `internal/tls.Manager` that
// already fronts the Tailscale magic-DNS cert path.
//
// **Hard ACME constraint**: TLS-ALPN-01 is validated by LE *only*
// on TCP/443. Either set `listenAddress: ":443"` directly OR
// configure an external port-forward / load-balancer mapping
// `WAN:443 → bridge:<listenPort>` and opt-in via
// `external443Mapping: true`. Validate enforces this in public
// mode + autocert.enabled.
type AutocertConfig struct {
	// Enabled toggles the autocert auto-pilot. False (default)
	// means the bridge serves only the self-signed cert. True
	// (in public mode + with a configured Domain + Email) means
	// the bridge mints + serves an LE cert for Domain.
	Enabled bool `yaml:"enabled,omitempty"`

	// Domain is the publicly-routable hostname the operator's iOS
	// clients (and the operator's browser) dial. Required when
	// `deployment.mode: public` is set; ignored otherwise.
	//
	// A host name alone. Normalize serves any other value as the host it
	// names (AutocertHost), and one that names none as
	// InvalidAutocertDomain, with a warning either way (backlog B66); and a
	// host that is not ASCII in its IDNA ASCII form, or as
	// InvalidAutocertDomain where it has none (backlog B744).
	//
	// Consumed by:
	//   - Admin Origin allowlist (PR 2)
	//   - autocert.Manager.HostPolicy (PR 3) — only Domain is
	//     accepted as a host for cert minting
	//   - tls.Manager SNI gate (PR 3) — only requests whose SNI
	//     matches Domain hit the autocert path
	//   - public mode's advertised endpoint, `https://<domain>:<listen
	//     port>`, in /v1/health and every pairing QR, and the startup
	//     banner
	Domain string `yaml:"domain,omitempty"`

	// Email is the operator's contact address registered with the
	// ACME directory. LE uses this to send expiry warnings and
	// service-disruption notices. Required when Enabled.
	Email string `yaml:"email,omitempty"`

	// CacheDir is the on-disk directory where autocert stores the
	// account key, issued certs, and pending challenge state.
	// Empty defaults to `<dataDir>/acme` at load time. Persistence
	// across restarts is load-bearing: wiping this dir between
	// restarts burns the LE duplicate-cert rate-limit budget
	// (5/week per registered domain).
	CacheDir string `yaml:"cacheDir,omitempty"`

	// UseStaging routes the ACME client at LE's staging directory
	// instead of production. Untrusted cert (browsers warn) but
	// no rate limits — useful during deployment-tuning when the
	// production rate limits would otherwise burn fast. Default
	// false (production).
	UseStaging bool `yaml:"useStaging,omitempty"`

	// External443Mapping documents that the operator runs an
	// external port-forward / load balancer that maps `WAN:443`
	// to the bridge's `listenAddress`. Required when `Enabled`
	// AND `listenAddress` doesn't already end in `:443` — without
	// it, LE's TLS-ALPN-01 challenge cannot reach the bridge.
	// True is the operator's promise that the mapping is in
	// place; Validate cannot probe the WAN side.
	External443Mapping bool `yaml:"external443Mapping,omitempty"`
}

// InvalidAutocertDomain is the host name Normalize stores in autocert.domain
// in place of a value that names no host AutocertHost can read (backlog
// B66): a name under .invalid, which RFC 6761 reserves as one that never
// resolves. Every consumer then reads a host that matches nothing and
// carries nothing the operator wrote, where the value itself was published
// in /v1/health and the pairing QR and printed in the banner. Such a value
// never worked: the ACME whitelist refuses it, no browser Origin and no TLS
// server name can equal it, and the app cannot parse the URL built from it.
// Blanking it instead would make Validate, which refuses an empty domain in
// public mode, stop a bridge from starting after an update, and its phones
// may still reach it through customEndpoints.
const InvalidAutocertDomain = "autocert-domain.invalid"

// autocertDomainServedAsItsHost and autocertDomainNamesNoHost are what
// Normalize logs, once per load, when it serves autocert.domain as the host
// it names, or as InvalidAutocertDomain.
const (
	autocertDomainServedAsItsHost = "autocert.domain is a host name alone; served without the scheme, " +
		"user name, password, port, path, query or fragment it carries; a save stores it that way"
	autocertDomainNamesNoHost = "autocert.domain names no host that can be read; served as " +
		InvalidAutocertDomain + ", a name that resolves nowhere, until it is set to the host name " +
		"clients dial; a save stores it that way"
	// autocertDomainHasNoIDNAForm and autocertDomainServedInIDNAForm are what
	// Normalize logs for a host that is not ASCII (backlog B744): one with
	// no IDNA ASCII form, served as InvalidAutocertDomain, and, below Warn,
	// one served in that form.
	autocertDomainHasNoIDNAForm = "autocert.domain names a host that is not ASCII and has no IDNA ASCII form, " +
		"which no certificate can carry; served as " + InvalidAutocertDomain + ", a name that resolves nowhere, " +
		"until it is set to the host name clients dial; a save stores it that way"
	autocertDomainServedInIDNAForm = "autocert.domain is served in its IDNA ASCII form, the form a certificate " +
		"carries; a save stores it that way"
)

// AutocertHost returns the host name an autocert.domain value names, or ""
// when it names none that can be read (backlog B66).
//
// The field is a host name alone, and every consumer wants one: public mode
// builds `https://<domain>:<listen port>` from it as a string, in /v1/health
// (which answers any caller) and in every pairing QR, the banner prints it,
// and the ACME host whitelist, the TLS SNI route and the console's Origin
// allowlist compare against it as a host. A hand edit that left
// `user:password@host` in it was published whole, and matched nothing any
// consumer compares, so the bridge could neither mint a certificate for it
// nor log a browser into its console. So the value is read the way a URL's
// authority is, and what it returns is the host alone: without a scheme, a
// user name and password, a port, a path, a query or a fragment.
//
// Three rules keep what it returns clean:
//   - An IP address, once a scheme, user information, a path, a query and
//     a fragment are removed, is returned as written: url.Parse reads one
//     written without brackets wrongly (2001:db8::1, alone or after
//     `user@`, as the host 2001:db8: and the port 1). Not bracketed
//     either: the console's Origin allowlist compares the domain with a
//     browser's Origin hostname, which carries no brackets, so an
//     unbracketed address is the one it can match. The URL public mode
//     builds from such a domain is not a valid one; that is backlog B152.
//   - Nothing that precedes an "@" is ever returned. An "@" after the first
//     "/", "?" or "#" could as well end user information a hand edit left
//     unescaped (url.Parse reads user:12/34@host as the host "user" and the
//     port 12), so a value with one there names no host that can be read.
//   - A value url.Parse cannot read as an authority names none either (a
//     password with a space in it).
//
// What it returns is a fixed point, so Normalize stays idempotent and
// `bridge init --domain`, which refuses a value this would change, takes
// back what Normalize stores. An IPv6 address keeps its brackets, and a zone
// its escape, for the same reason.
func AutocertHost(value string) string {
	v := strings.TrimSpace(value)
	if v == "" {
		return ""
	}
	rest := v
	if i := strings.Index(v, "://"); i > 0 && isURLScheme(v[:i]) {
		rest = v[i+len("://"):]
	}
	authority := rest
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		if strings.Contains(rest[i:], "@") {
			return ""
		}
		authority = rest[:i]
	}
	if i := strings.LastIndex(authority, "@"); i >= 0 {
		authority = authority[i+1:]
	}
	if _, err := netip.ParseAddr(authority); err == nil {
		return authority
	}
	u, err := url.Parse("//" + rest)
	if err != nil {
		return ""
	}
	host := u.Hostname()
	if strings.Contains(host, ":") {
		host = "[" + strings.ReplaceAll(host, "%", "%25") + "]"
	}
	return host
}

// isURLScheme reports whether s is a URL scheme as RFC 3986 spells one: a
// letter, then letters, digits, "+", "-" or ".".
func isURLScheme(s string) bool {
	for i, r := range s {
		switch {
		case 'a' <= r && r <= 'z', 'A' <= r && r <= 'Z':
		case i > 0 && ('0' <= r && r <= '9' || r == '+' || r == '-' || r == '.'):
		default:
			return false
		}
	}
	return s != ""
}

// hostForURL writes host, a host AutocertHost returned, as a URL's
// authority writes one: an IPv6 address written without brackets in
// brackets, its zone escaped, and anything else as it is. Only for naming the
// field in Normalize's warning (urlFieldForLog cannot read
// `https://2001:db8::1`); the stored domain keeps its own spelling.
func hostForURL(host string) string {
	if ip, err := netip.ParseAddr(host); err == nil && ip.Is6() {
		return "[" + strings.ReplaceAll(host, "%", "%25") + "]"
	}
	return host
}

// listenAddrIsPort443 reports whether the configured ListenAddress
// binds TCP/443. Used by the autocert gate: LE's TLS-ALPN-01
// validator connects to the SNI host on TCP/443 exclusively, so
// either the bridge listens on :443 directly OR the operator has
// promised an external port-forward (via
// `autocert.external443Mapping: true`).
//
// Tolerant of the conventional bind shapes:
//   - ":443"               (any-interface)
//   - "0.0.0.0:443"        (explicit any-interface IPv4)
//   - "[::]:443"           (IPv6 any)
//   - "192.0.2.10:443"     (specific interface)
//   - "[2001:db8::1]:443"  (IPv6 literal)
func listenAddrIsPort443(addr string) bool {
	if addr == "" {
		return false
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	return port == "443"
}

// isSHA256Hex reports whether s is exactly 64 hex characters — the
// shape of a hex-encoded SHA-256 digest (demo.tokenSHA256).
func isSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// EffectiveAutocertCacheDir returns the autocert account + cert
// cache directory. When Autocert.CacheDir is set, it's used
// verbatim; when empty, defaults to <dataDir>/acme. Caller
// resolves DataDir before consulting this so the default tracks
// the actual data root across deployments.
func (c *Config) EffectiveAutocertCacheDir() string {
	if c.Autocert.CacheDir != "" {
		return c.Autocert.CacheDir
	}
	return filepath.Join(c.DataDir, "acme")
}

// MDNSConfig controls the Bonjour `_onebit-bridge._tcp` service
// advertisement. Defaults differ by deployment posture:
//
//   - Loopback (default): mDNS is ON. Home LAN deployments rely on
//     it for iOS auto-discovery — without mDNS, every new device
//     would need a manual pair URL.
//   - Public: mDNS is OFF. A VPS has no local LAN to advertise on
//     (the bridge's interfaces are routable WAN addresses);
//     emitting Bonjour records would be a no-op at best and a
//     small attack-surface leak at worst (TXT records expose the
//     bridge's protocol version + library name).
//
// `Enabled` is a pointer so applyDefaults can distinguish
// "missing field, apply posture-default" from "explicit
// operator override" — same shape `IntegrityConfig.VariantSweepIntervalSec`
// uses for the same reason. Always read via `EffectiveMDNSEnabled()`;
// never dereference Enabled directly (nil-deref hazard).
type MDNSConfig struct {
	Enabled *bool `yaml:"enabled,omitempty"`
}

// EffectiveMDNSEnabled returns the resolved mDNS posture: explicit
// operator value when set, otherwise the deployment-mode default
// (true for loopback, false for public).
//
// Tolerates either form at the YAML layer; the pointer indirection
// is the single source of truth for missing-vs-explicit.
func (c *Config) EffectiveMDNSEnabled() bool {
	if c.MDNS.Enabled != nil {
		return *c.MDNS.Enabled
	}
	return !c.IsPublic()
}

// IsPublic reports whether the configured deployment mode is "public".
// Errors during EffectiveMode resolution (unknown values) are treated
// as non-public — Validate surfaces the typo separately at load time,
// and we don't want a typo to silently relax the loopback gate.
func (c *Config) IsPublic() bool {
	mode, err := c.Deployment.EffectiveMode()
	if err != nil {
		return false
	}
	return mode == DeploymentModePublic
}

// DLNAConfig governs the opt-in DLNA MediaServer the bridge exposes
// on its own parallel http.Server, for the home network only: the
// listener and SSDP announce and serve only the LAN-eligible interfaces'
// private and link-local addresses, and refuse connections to this host's
// tailnet addresses (backlog B48) and to a LAN interface's public address
// (B687), except for one address ListenAddress names (below). This checks
// the local destination, not the peer: a tailnet peer can still reach a
// served private address through a subnet router. Disabled by default —
// operators who pair iOS with a DLNA renderer (Chord 2go, Lumin, dCS
// Network Bridge, etc.) flip Enabled to advertise.
//
// **Public deployment refusal**: even when Enabled is true here, the
// dlna.ShouldEnableDLNA gate in cmd/bridge/main.go REFUSES to bind
// the listener when Config.IsPublic() is true. SSDP multicast on a
// public-internet VPS subnet is undefined behaviour AND would
// advertise the operator's library to the open internet — the gate
// is non-negotiable. Document in operator-facing release notes.
type DLNAConfig struct {
	// Enabled flips the feature on. Default false.
	Enabled bool `yaml:"enabled,omitempty"`

	// ListenAddress is the TCP bind for the DLNA HTTP server.
	// Default ":7790" — chosen to sit alongside the existing
	// :7788 (API) / :7789 (admin) range without colliding with
	// anything else the bridge binds. A wildcard (any spelling of it)
	// takes a connection on every address and serves only the
	// LAN-eligible interfaces' private and link-local ones; an address
	// pinned off the LAN (the tailnet's, or one in 100.64/10) serves
	// nothing. A public address written here as an IP literal is the
	// one way to have DLNA serve a public address (B687): the listener
	// serves that address alone, and the library is then reachable
	// without authentication from wherever that address routes, the
	// internet included. A host name never opts in.
	ListenAddress string `yaml:"listenAddress,omitempty"`

	// FriendlyName is the DLNA-advertised device name surfaced
	// in renderer "select source" UIs. Defaults to "1-bit Bridge"
	// when empty.
	FriendlyName string `yaml:"friendlyName,omitempty"`

	// AllowTsnet is RESERVED and has no effect: setting it changes
	// nothing. DLNA serves the home network only (backlog B48): the
	// listener and SSDP refuse every address off the LAN-eligible
	// interfaces, the tailnet's included, and nothing reads this key.
	// It is kept, not deleted, because Load refuses an unknown key and
	// a config that sets it must still load
	// (TestADLNAConfigThatSetsAllowTsnetStillLoads). It is reserved for
	// a real opt-in that would pass the tsnet interface's name to the
	// pickers and to what the listener serves; until one exists, a
	// renderer on the tailnet cannot reach DLNA. (It was meant for the
	// uncommon case where a renderer and the phone are both on the
	// tailnet: SSDP multicast does not traverse Tailscale's tunnel,
	// verified 2026-05-26.)
	AllowTsnet bool `yaml:"allowTsnet,omitempty"`

	// TelemetryEnabled wires the per-request middleware that
	// captures User-Agent / Range / status / bytes per renderer
	// connection into a bounded ring buffer. Default true —
	// overhead is sub-millisecond per request and the data feeds
	// vendor-profile refinement + the adaptive chunk allocator's
	// network multiplier coefficients. Operators on resource-
	// constrained deploys can opt out.
	TelemetryEnabled *bool `yaml:"telemetryEnabled,omitempty"`

	// Discovery configures the SSDP M-SEARCH client + renderer
	// cache that powers `GET /v1/renderers`. Wired in PR 5 of the
	// DLNA roadmap. Optional — defaults preserve the v1.4 behaviour
	// of no renderer-discovery surface when the operator hasn't
	// explicitly opted in.
	Discovery DLNADiscoveryConfig `yaml:"discovery,omitempty"`
}

// DLNADiscoveryConfig governs the opt-in SSDP renderer discovery
// surface — the bridge runs an M-SEARCH client on its LAN-eligible
// interface, caches discovered MediaRenderers, and exposes the cache
// via `GET /v1/renderers`. Companion to the DLNA MediaServer
// (Enabled-gate above): both have to be on for iOS clients to use
// bridge-mediated renderer discovery as a cross-network path.
//
// **Discovery is gated behind `DLNA.Enabled`** — running the
// discovery client without the MediaServer is a coherent
// configuration but not one we surface UX for (the
// `rendererDiscovery` feature flag in /v1/health depends on the
// DLNA package being initialized). Operators who want
// discovery-only deployments are an edge case for a future PR.
//
// **Public-mode refusal applies upstream** at the same chokepoint
// as the MediaServer — `dlna.ShouldEnableDLNA(...)` returning
// false skips Discovery startup regardless of this field's value.
type DLNADiscoveryConfig struct {
	// Enabled flips renderer discovery on. Default false — the
	// MediaServer can run without discovery, but discovery is
	// noisier (periodic multicast) and operators may not want it
	// surfaced when they're using SSDP-direct iOS pairing.
	Enabled bool `yaml:"enabled,omitempty"`

	// MSearchIntervalSeconds is the M-SEARCH cadence. Default
	// 30s — matches the v1 plan. Tunable for operators whose
	// renderers are slow to respond / whose LAN is saturated.
	MSearchIntervalSeconds int `yaml:"msearchIntervalSeconds,omitempty"`

	// RendererTTLSeconds is the staleness window. Default 60s —
	// must be > MSearchIntervalSeconds so one missed cycle
	// doesn't evict a still-online renderer.
	RendererTTLSeconds int `yaml:"rendererTTLSeconds,omitempty"`
}

// DefaultDLNADiscoveryMSearchInterval is the cadence used when
// DLNADiscoveryConfig leaves MSearchIntervalSeconds empty.
const DefaultDLNADiscoveryMSearchInterval = 30 * time.Second

// DefaultDLNADiscoveryRendererTTL is the staleness window used
// when DLNADiscoveryConfig leaves RendererTTLSeconds empty.
const DefaultDLNADiscoveryRendererTTL = 60 * time.Second

// EffectiveMSearchInterval returns the operator value (as time.Duration)
// when positive, otherwise the default.
func (d DLNADiscoveryConfig) EffectiveMSearchInterval() time.Duration {
	if d.MSearchIntervalSeconds > 0 {
		return time.Duration(d.MSearchIntervalSeconds) * time.Second
	}
	return DefaultDLNADiscoveryMSearchInterval
}

// EffectiveRendererTTL returns the operator value (as time.Duration)
// when positive, otherwise the default.
func (d DLNADiscoveryConfig) EffectiveRendererTTL() time.Duration {
	if d.RendererTTLSeconds > 0 {
		return time.Duration(d.RendererTTLSeconds) * time.Second
	}
	return DefaultDLNADiscoveryRendererTTL
}

// DefaultDLNAListenAddress is the TCP bind used when DLNAConfig
// leaves ListenAddress empty.
const DefaultDLNAListenAddress = ":7790"

// DefaultDLNAFriendlyName is the device name advertised when
// DLNAConfig leaves FriendlyName empty.
const DefaultDLNAFriendlyName = "1-bit Bridge"

// EffectiveDLNAListenAddress returns the operator value when set,
// otherwise DefaultDLNAListenAddress.
func (d DLNAConfig) EffectiveDLNAListenAddress() string {
	if a := strings.TrimSpace(d.ListenAddress); a != "" {
		return a
	}
	return DefaultDLNAListenAddress
}

// EffectiveDLNAFriendlyName returns the operator value when set,
// otherwise DefaultDLNAFriendlyName.
func (d DLNAConfig) EffectiveDLNAFriendlyName() string {
	if n := strings.TrimSpace(d.FriendlyName); n != "" {
		return n
	}
	return DefaultDLNAFriendlyName
}

// EffectiveDLNATelemetryEnabled defaults true when the YAML omits
// the field; explicit `false` honored.
func (d DLNAConfig) EffectiveDLNATelemetryEnabled() bool {
	if d.TelemetryEnabled == nil {
		return true
	}
	return *d.TelemetryEnabled
}

// UpscaleConfig governs the optional offline PCM-upscaling feature
// introduced in v1.2. Disabled by default — operators must explicitly
// opt in via `upscale.enabled: true`. When disabled:
//   - the `bridge upscale` CLI exits with a friendly "feature is
//     disabled" error.
//   - the `POST /v1/upscale` endpoint returns 503 `upscale_disabled`.
//   - the manifest provider does not splice `Variants` into Track
//     responses even if `track_variants` rows exist on disk.
//   - `/v1/health` reports `upscaleEnabled: false`.
//
// When enabled, the feature also needs a usable `sox` (on PATH,
// with FLAC support), which `bridge serve` checks LIVE through a
// probe it caches for 30 s: without one the feature stays off, as
// it does with the flag off, and the rest of the server keeps
// running. Enabled itself is never rewritten, so installing sox
// turns the feature on with no restart.
//
// `track_variants` table is created unconditionally (additive
// schema, no harm in empty); only the read/write paths are gated.
// This means a user can: enable → run `bridge upscale` → variants
// populate → disable → variants disappear from manifest → re-enable
// → variants reappear without re-conversion.
type UpscaleConfig struct {
	// Enabled is the master toggle. Default false.
	Enabled bool `yaml:"enabled,omitempty"`

	// OptimizeEnabled gates the CarPlay-optimize feature
	// (`optimized-*` variant class — downsample to 16-bit /
	// 44.1k or 48k for fast cellular CarPlay playback).
	// Pointer-bool so the default is true when the field is
	// absent (`nil` → enabled); operators on storage-constrained
	// hosts can opt out via `optimizeEnabled: false`. Ignored
	// when `Enabled` is false (the master toggle covers both).
	OptimizeEnabled *bool `yaml:"optimizeEnabled,omitempty"`

	// Workers is the size of the long-lived transcode worker pool
	// `bridge serve` builds on every bridge (the live gate decides
	// whether it is given work, #781). Zero (the default)
	// resolves to min(NumCPU-1, 4) at startup. Operators with beefy
	// hosts can raise; small-box deployments (Pi) should leave at
	// the default to avoid starving downloads / pairing requests.
	Workers int `yaml:"workers,omitempty"`

	// QueueCap is the hard cap on the worker pool's pending-job
	// channel. POST /v1/upscale enqueues are non-blocking and drop
	// to a 503 `queue_full` response when the channel can't accept
	// more — protects against a user spamming "Generate" on their
	// 50k-track library exhausting memory or wedging the HTTP path.
	// Zero (the default) resolves to DefaultUpscaleQueueCap.
	QueueCap int `yaml:"queueCap,omitempty"`

	// TargetRate selects the resampler output rate. "auto" (the
	// default) picks 176400 Hz for 44.1-family sources and 192000
	// Hz for 48-family sources. Explicit numeric values override
	// the auto pick (e.g. "352800" for DSD-friendly DACs that
	// prefer the next octave up). Sources at or above the chosen
	// rate are skipped — never downsample.
	TargetRate string `yaml:"targetRate,omitempty"`

	// TargetBits is the output bit depth. 24 (the default) is the
	// sweet spot for FLAC: lower ceiling than 32-bit float but
	// 96 dB above the audible noise floor and well below any
	// realistic dither quantisation noise. 16 and 32 are accepted.
	// A job whose file is not that depth is not published: sox
	// 14.4.2 exits 0 after refusing to encode 32-bit FLAC and writes
	// a shallower stream. That fallback fails the job and strikes
	// nothing — it is the host's sox, not the file (backlog B271).
	// A build that writes 32-bit STREAMINFO still publishes it.
	// A config that names 32 still loads: refusing it here would
	// stop a running service. bridge doctor warns instead.
	TargetBits int `yaml:"targetBits,omitempty"`

	// VariantsDir lets operators relocate upscaled FLAC sidecars off
	// the bridge's data partition onto any writable mount they have
	// space on — external drive, secondary disk, dedicated NAS subdir.
	// Empty (the default) falls through to `<dataDir>/transcoded/`
	// (preserved historical layout — no existing install breaks).
	//
	// MUST be an absolute path. MUST NOT resolve under any library
	// root (catastrophic — variants tangled with source files would
	// confuse the scanner AND collide with the read-only library
	// invariant from PR #75). Validation in `Config.Validate` enforces
	// both constraints; the directory itself is created on first
	// upscale via `os.MkdirAll`.
	//
	// On-disk layout under VariantsDir is source-path-mirrored
	// (`<artist>/<album>/<basename>.<variantID>.flac` style) so
	// operators with write access to their library can `mv` the
	// variants dir contents into the library and slot variants next
	// to source files. The DB lookup remains the only path-resolution
	// mechanism — moves do NOT change the wire shape; iOS doesn't
	// care.
	VariantsDir string `yaml:"variantsDir,omitempty"`

	// AutoOptimize pre-generates `optimized-*` variants in the
	// background instead of waiting for a device to ask. Opt-in.
	AutoOptimize AutoOptimizeConfig `yaml:"autoOptimize,omitempty"`

	// DSDRender gates the DSD → PCM renditions (`optimized-dsd-*` for
	// CarPlay / wireless / speaker playback, `pcm-*` for a wired DAC
	// that cannot take the file's DSD rate). Opt-in like `enabled` and
	// `autoOptimize.enabled` themselves: flipping it on lets the
	// auto-optimize sweep read the whole DSD library (a B2 mount, on the
	// author's host) and adds an ffmpeg-with-DSD-decoders requirement,
	// so it stays an explicit operator act. Ignored when `Enabled` is
	// false (the master toggle covers every rendition kind).
	DSDRender DSDRenderConfig `yaml:"dsdRender,omitempty"`

	// TempDir is where a DSD render's Stage A scratch lives — int32
	// audio at the target rate for the whole track, i.e. up to several
	// GB per in-flight job — under a bridge-owned `1-bit-bridge-render/`
	// subdirectory. Empty (the default) is the OS temp dir. It is
	// deliberately NOT derived from VariantsDir: on a host whose variants
	// dir is a network / FUSE mount the scratch must stay on local disk,
	// where the two sox stages that read it back are not paying a
	// round-trip per read. MUST be absolute when set and MUST NOT sit
	// under a library root (validated like VariantsDir); the
	// subdirectory itself is created on the first render.
	TempDir string `yaml:"tempDir,omitempty"`

	// MinFreeBytes is what a conversion leaves free on the disk of the
	// converted copies and on that of its temporary files, once where the
	// two are one disk. It holds for every conversion: one a device asks
	// for, a batch, the automatic sweep's, and the upscale, optimize and
	// render commands'. One that would leave less is refused as it is asked
	// for; as each one starts the question is asked again, with what the
	// conversions beside it may still write counted in, and one that does
	// not fit then waits for one of those to end, or fails when none runs.
	// What other programs write meanwhile is not counted, another bridge's
	// conversions among them.
	//
	// Missing, 0 or negative is DefaultUpscaleMinFreeBytes (1 GiB). Where
	// the system's temporary directory is a small disk and TempDir is not
	// set, set TempDir, or a lower number here. The automatic sweep stops
	// at a floor of its own as it queues (AutoOptimize.MinFreeBytes). Set
	// here alone: the console has no field for it.
	MinFreeBytes int64 `yaml:"minFreeBytes,omitempty"`
}

// DefaultUpscaleMinFreeBytes is 1 GiB, what a conversion leaves free where
// upscale.minFreeBytes does not say.
const DefaultUpscaleMinFreeBytes int64 = 1 << 30

// EffectiveMinFreeBytes resolves what a conversion leaves free on each disk
// it writes to. Zero and a negative number take the default, as the sweep's
// own floor does: there is no spelling in the YAML for "fill the disk".
func (u UpscaleConfig) EffectiveMinFreeBytes() int64 {
	if u.MinFreeBytes > 0 {
		return u.MinFreeBytes
	}
	return DefaultUpscaleMinFreeBytes
}

// DSDRenderConfig gates the DSD → PCM renditions. Its own struct rather
// than a bare bool so the knobs a later slice adds (a rate cap, a tier
// switch) land beside the flag they qualify.
type DSDRenderConfig struct {
	// Enabled turns the renditions on. Default false — see
	// UpscaleConfig.DSDRender for why this is opt-in.
	Enabled bool `yaml:"enabled,omitempty"`
}

// AutoOptimizeConfig gates and bounds the serve-side sweeper that
// pre-generates CarPlay-optimized variants.
//
// **Why it exists**: `optimized-*` variants are otherwise minted
// lazily, on demand. iOS's CarPlay routing (`resolveVariantID` tier 0)
// asks for one when the car is the active output and, finding none,
// plays the hi-res SOURCE while firing a fire-and-forget generate
// request — so only the NEXT play of that track is cheap. On a shuffle
// across a large library nearly every play is a first play, and the
// bandwidth saving the feature exists for almost never lands. The
// download path is better but still stalls the job up to 90 s waiting
// for the transcode, falling back to the source on timeout.
//
// Ignored unless `Upscale.Enabled` AND `EffectiveOptimizeEnabled()`
// are both true — the sweeper rides the same pool and the same
// eligibility gate as the on-demand path.
type AutoOptimizeConfig struct {
	// Enabled turns the sweeper on. Default false — pre-generating
	// spends disk and CPU on tracks nobody has asked for yet, which
	// is the operator's call to make.
	//
	// Read LIVE on every sweep (not snapshotted at startup), so an
	// admin Settings flip hot-applies via a sweeper nudge — the
	// `duplicates.filter` precedent. The POOL still needs
	// `upscale.enabled` at boot, so that outer gate stays
	// restart-required.
	Enabled bool `yaml:"enabled,omitempty"`

	// IntervalSec is the periodic sweep cadence. Zero (the default)
	// inherits `scanIntervalSec`, which is the right coupling: the
	// scanner is what discovers new tracks, and the post-scan hook
	// already nudges an immediate sweep, so the tick is only a
	// safety net for candidates a nudge missed.
	IntervalSec int `yaml:"intervalSec,omitempty"`

	// MaxPerSweep caps how many jobs one sweep hands to the queue, over
	// both its lists and whatever the queue answers: queued, already in
	// flight, or an error. It is no limit on the tracks a sweep looks at,
	// so the ones it passes over never use it up (backlog B1861). Zero
	// resolves to DefaultAutoOptimizeMaxPerSweep.
	//
	// **Not just a queue guard**: `UpsertVariant` strict-advances the
	// parent track's `indexed_at`, which is what iOS delta-sync
	// filters on. Without a cap, enabling this on a library with
	// thousands of eligible tracks would push one delta row per
	// generated variant to every paired device in a single burst.
	// The cap turns that into a drip.
	MaxPerSweep int `yaml:"maxPerSweep,omitempty"`

	// MinFreeBytes is the free-space floor on the variants volume.
	// A sweep stops enqueuing once the projected output would push
	// available space below it. Zero resolves to
	// DefaultAutoOptimizeMinFreeBytes (5 GiB).
	//
	// The console makes its smaller album covers ahead only while the
	// artwork cache's disk has that much free, with this sweep on or
	// off. Below it each is made when somebody first looks at it.
	//
	// The per-batch `diskPreflight` the on-demand path uses is a
	// point check; a sweeper that runs forever needs a running one,
	// and the two live bridges differ by six orders of magnitude in
	// headroom (a B2 mount vs. a Windows box's local disk), so this
	// is the knob that makes one default safe on both.
	MinFreeBytes int64 `yaml:"minFreeBytes,omitempty"`
}

// Auto-optimize sweeper defaults. Deliberately conservative: the
// feature is speculative work, so its failure mode should be "slower
// than the operator hoped", never "filled the disk" or "flooded every
// paired device with a delta".
const (
	// DefaultAutoOptimizeMaxPerSweep bounds the jobs of one sweep.
	// 200 tracks at typical optimize throughput is on the order of a
	// few minutes of pool time — enough to make visible progress
	// between sweeps without monopolising the queue.
	DefaultAutoOptimizeMaxPerSweep = 200

	// DefaultAutoOptimizeMinFreeBytes keeps 5 GiB free on the
	// variants volume.
	DefaultAutoOptimizeMinFreeBytes int64 = 5 << 30
)

// EffectiveMaxPerSweep resolves the cap on one sweep's jobs, defaulting
// at zero. A negative value is treated as the default rather than as
// "unlimited" — the cap is a safety property, so the ambiguous input
// resolves to the safe reading.
func (a AutoOptimizeConfig) EffectiveMaxPerSweep() int {
	if a.MaxPerSweep > 0 {
		return a.MaxPerSweep
	}
	return DefaultAutoOptimizeMaxPerSweep
}

// EffectiveMinFreeBytes resolves the free-space floor. Negative
// resolves to the default for the same fail-safe reason as
// EffectiveMaxPerSweep; an explicit 0 also takes the default, so
// there is deliberately no YAML spelling for "ignore free space".
func (a AutoOptimizeConfig) EffectiveMinFreeBytes() int64 {
	if a.MinFreeBytes > 0 {
		return a.MinFreeBytes
	}
	return DefaultAutoOptimizeMinFreeBytes
}

// EffectiveWorkers resolves the runtime worker count from the YAML
// field, applying the min(NumCPU-1, 4) default at zero. Centralised
// so the CLI and the serve-side pool can't disagree on the floor.
func (u UpscaleConfig) EffectiveWorkers() int {
	if u.Workers > 0 {
		return u.Workers
	}
	n := numCPUMinusOne()
	if n > 4 {
		n = 4
	}
	if n < 1 {
		n = 1
	}
	return n
}

// EffectiveQueueCap resolves the pending-job channel cap, defaulting
// to DefaultUpscaleQueueCap when the YAML field is zero.
func (u UpscaleConfig) EffectiveQueueCap() int {
	if u.QueueCap > 0 {
		return u.QueueCap
	}
	return DefaultUpscaleQueueCap
}

// EffectiveOptimizeEnabled returns the optimize-feature gate value
// with nil-defaulting-to-true. Operators who never touch the field
// inherit the on-by-default behavior; `optimizeEnabled: false` in
// YAML explicitly opts out (storage-constrained hosts who only
// want upscale).
func (u UpscaleConfig) EffectiveOptimizeEnabled() bool {
	if u.OptimizeEnabled == nil {
		return true
	}
	return *u.OptimizeEnabled
}

// EffectiveTargetBits resolves the output bit depth. Defaults to 24.
func (u UpscaleConfig) EffectiveTargetBits() int {
	switch u.TargetBits {
	case 16, 24, 32:
		return u.TargetBits
	default:
		return 24
	}
}

// EffectiveTargetRate returns the YAML field's literal value when
// set, or "auto" (the default) when empty. Validation happens at
// the call site in the transcode package, where the source rate
// is in scope.
func (u UpscaleConfig) EffectiveTargetRate() string {
	if u.TargetRate == "" {
		return "auto"
	}
	return u.TargetRate
}

// EffectiveBootstrapTargetRate resolves a concrete integer Hz value
// for seeding the DB-backed operator-controlled upscale target on
// first run. The legacy `TargetRate` field accepts "auto" (the
// source-rate-aware default) and arbitrary strings for the
// per-track CLI / HTTP path; the new v1.3 operator-driven model
// stores a fixed integer in scan_state that admin Settings edits.
//
// Resolution order:
//   - explicit numeric string (e.g. "192000") → parsed and returned
//   - "auto" or unset → DefaultBootstrapTargetRate (192000 Hz)
//   - parse failure → DefaultBootstrapTargetRate (don't fail boot
//     on a malformed YAML; admin Settings can correct via UI)
//
// Called once by cmd/bridge/main.go at boot: if scan_state has no
// upscale_target_hz row, seed it via Store.SetUpscaleTarget(this,
// EffectiveBootstrapTargetBits()).
func (u UpscaleConfig) EffectiveBootstrapTargetRate() int {
	target := strings.TrimSpace(u.TargetRate)
	if target == "" || target == "auto" {
		return DefaultBootstrapTargetRate
	}
	if n, err := strconv.Atoi(target); err == nil && n > 0 {
		return n
	}
	return DefaultBootstrapTargetRate
}

// EffectiveBootstrapTargetBits is the int counterpart to
// EffectiveBootstrapTargetRate for the scan_state seed. Reuses the
// existing EffectiveTargetBits resolver (16/24/32 with 24 default)
// so the operator-facing default matches the legacy CLI behaviour.
func (u UpscaleConfig) EffectiveBootstrapTargetBits() int {
	return u.EffectiveTargetBits()
}

// EffectiveVariantsDir resolves the absolute on-disk directory the
// transcode pool writes variant sidecars to. Explicit YAML setting
// wins; empty falls through to the legacy `<dataDir>/transcoded/`
// path so existing installs without a `variantsDir` setting are
// unaffected.
//
// Centralised so every consumer (transcode pool, admin "Stored at"
// surface, free-space probe, CLI `bridge variants move`) reads from
// one helper and can't drift. Mirrors the
// `EffectiveBootstrapTargetRate` convention.
//
// Pure / no I/O. Validation (must be absolute, must not be under a
// library root) lives in `Config.Validate` so a misconfiguration
// fails fast at boot — by the time this helper is called, the path
// has already been vetted.
func (u UpscaleConfig) EffectiveVariantsDir(dataDir string) string {
	if u.VariantsDir != "" {
		return u.VariantsDir
	}
	// Delegate to the transcode default helper via the
	// well-known subdir name. Inlined here to avoid a config →
	// transcode import (config is the foundation; transcode
	// imports config). The constant value MUST track
	// transcode.OutputDirSubdir.
	return filepath.Join(dataDir, defaultVariantsSubdir)
}

// AnalysisConfig governs the optional offline audio-analysis feature
// (`bridge analyze`) — Phase 1 computes a peak waveform sidecar per
// track for the iOS scrubber. Disabled by default; opt in here AND
// install sox (the same dependency upscaling uses — analysis decodes
// through it). A `true` config without a usable sox keeps the feature
// off, judged live as for upscaling, so installing sox turns it on with
// no restart.
type AnalysisConfig struct {
	// Enabled is the master toggle. Default false.
	Enabled bool `yaml:"enabled,omitempty"`

	// Workers is the size of the long-lived analysis worker pool.
	// Zero (the default) resolves to max(1, NumCPU/2) — half the cores,
	// because each decoder streams a multi-MB PCM buffer and we leave
	// headroom for media streaming on Pi/NAS-class hosts.
	Workers int `yaml:"workers,omitempty"`

	// QueueCap bounds the pending-job channel; enqueues past it are
	// rejected (ErrQueueFull) rather than blocking. Zero resolves to
	// DefaultAnalysisQueueCap.
	QueueCap int `yaml:"queueCap,omitempty"`
}

// EffectiveWorkers resolves the analysis worker count: explicit YAML
// value wins; zero defaults to max(1, NumCPU/2). Lower than upscaling's
// floor by design — analysis is heavier per job (full decode) and runs
// as a background batch.
func (a AnalysisConfig) EffectiveWorkers() int {
	if a.Workers > 0 {
		return a.Workers
	}
	n := runtime.NumCPU() / 2
	if n < 1 {
		n = 1
	}
	return n
}

// EffectiveQueueCap resolves the pending-job channel cap, defaulting to
// DefaultAnalysisQueueCap when the YAML field is zero.
func (a AnalysisConfig) EffectiveQueueCap() int {
	if a.QueueCap > 0 {
		return a.QueueCap
	}
	return DefaultAnalysisQueueCap
}

// FingerprintConfig governs the optional acoustic-fingerprinting fallback for
// the enricher: when text matching finds no acceptable MusicBrainz candidate,
// fpcalc (Chromaprint) fingerprints the audio and AcoustID identifies the
// recording from the sound itself.
//
// Disabled by default; opt in here AND install fpcalc AND supply an AcoustID
// application key. A `true` config missing either degrades to feature-off
// in-memory at startup with a stderr line, exactly like upscaling and
// analysis — a host that cannot fingerprint must still boot and serve.
//
// FLAC-only in practice today, which is a consequence rather than a policy:
// the gate needs a container-derived duration to check the match against, and
// `Track.Duration` is populated only by the FLAC and DSF extractors (DSD is
// excluded separately — fpcalc's handling of it is unreliable). Extending the
// other extractors would widen this automatically.
type FingerprintConfig struct {
	// Enabled is the master toggle. Default false.
	// Env: BRIDGE_FINGERPRINT_ENABLED.
	Enabled bool `yaml:"enabled,omitempty"`

	// APIKey is the AcoustID application key, registered free at
	// https://acoustid.org/new-application
	//
	// Precedence matches TailscaleConfig.AuthKey: the ACOUSTID_API_KEY
	// environment variable wins, this field is the fallback for operators who
	// cannot set env vars. Keep it out of version control.
	//
	// The bridge deliberately ships no built-in key. A key embedded in an
	// open-source binary is shared by every install, which is how it gets
	// rate-limited and then revoked for everyone.
	APIKey string `yaml:"apiKey,omitempty"`

	// UserKey is the operator's own AcoustID user key: APIKey names the program
	// that asks, this one the person. It is free, and shown, signed in, at
	// https://acoustid.org/api-key
	//
	// From 1 January 2027 AcoustID refuses a lookup without one (code 21); until
	// then it answers one all the same. Whether a lookup needs one is the
	// service's to decide, so nothing in the bridge requires it.
	//
	// ACOUSTID_USER_KEY wins over this field, as ACOUSTID_API_KEY does over
	// APIKey. Keep it out of version control too.
	UserKey string `yaml:"userKey,omitempty"`

	// Workers is the size of the fingerprint worker pool. Zero (the default)
	// resolves to 1 — deliberately NOT NumCPU-derived like analysis.
	//
	// On a network-backed library each worker pulls whole files through the
	// mount, so parallelism multiplies cache pressure by N: on an rclone VFS
	// with a bounded cache that evicts whatever the operator is actually
	// listening to. Operators on local disk can raise it freely.
	Workers int `yaml:"workers,omitempty"`

	// MaxPerRun caps how many tracks one sweep fingerprints. Zero resolves to
	// DefaultFingerprintMaxPerRun.
	//
	// This is the blast-radius knob, not a throughput knob: it turns an
	// unbounded first pass over a large backlog into a bounded chunk that
	// repeats each sweep, which matters most on a metered or cached mount.
	MaxPerRun int `yaml:"maxPerRun,omitempty"`

	// LengthSeconds is how much audio to fingerprint. Zero resolves to
	// acoustid.DefaultLengthSeconds (120).
	//
	// Exposed for CPU-starved hosts, but lowering it trades match confidence:
	// AcoustID's reference fingerprints are built at 120s. It does NOT reduce
	// egress on a network mount — rclone's default read chunk (128 MiB)
	// exceeds every music file, so the first read fetches the whole object
	// regardless of how little is decoded.
	LengthSeconds int `yaml:"lengthSeconds,omitempty"`

	// SweepIntervalHours is how often the sweep runs. Zero resolves to
	// DefaultFingerprintSweepHours.
	SweepIntervalHours int `yaml:"sweepIntervalHours,omitempty"`
}

// EffectiveWorkers resolves the worker count: explicit YAML wins; zero
// defaults to 1. See the Workers docblock for why this does not scale with
// NumCPU the way upscaling and analysis do.
func (f FingerprintConfig) EffectiveWorkers() int {
	if f.Workers > 0 {
		return f.Workers
	}
	return 1
}

// EffectiveMaxPerRun resolves the per-sweep cap.
func (f FingerprintConfig) EffectiveMaxPerRun() int {
	if f.MaxPerRun > 0 {
		return f.MaxPerRun
	}
	return DefaultFingerprintMaxPerRun
}

// EffectiveLength resolves how much audio to fingerprint.
func (f FingerprintConfig) EffectiveLength() time.Duration {
	if f.LengthSeconds > 0 {
		return time.Duration(f.LengthSeconds) * time.Second
	}
	return DefaultFingerprintLengthSeconds * time.Second
}

// EffectiveSweepInterval resolves the sweep cadence.
func (f FingerprintConfig) EffectiveSweepInterval() time.Duration {
	if f.SweepIntervalHours > 0 {
		return time.Duration(f.SweepIntervalHours) * time.Hour
	}
	return DefaultFingerprintSweepHours * time.Hour
}

// ResolvedAPIKey returns the AcoustID application key, preferring the
// environment.
func (f FingerprintConfig) ResolvedAPIKey() string {
	return acoustIDKey("ACOUSTID_API_KEY", f.APIKey)
}

// ResolvedUserKey returns the operator's AcoustID user key by the same rule.
func (f FingerprintConfig) ResolvedUserKey() string {
	return acoustIDKey("ACOUSTID_USER_KEY", f.UserKey)
}

// acoustIDKey is the one rule both AcoustID keys resolve by: the variable wins,
// then what the file holds, each trimmed, and blanks alone are no key.
//
// Resolved at the CONSUMER rather than in applyEnvOverrides, matching how
// tsnet reads TS_AUTHKEY: it keeps the secret out of the persisted config that
// Save() writes back, so an operator using the env var never finds their key
// copied into bridge.yaml on disk.
func acoustIDKey(variable, filed string) string {
	if v := strings.TrimSpace(os.Getenv(variable)); v != "" {
		return v
	}
	return strings.TrimSpace(filed)
}

// DuplicatesConfig governs serve-time duplicate suppression: the
// post-scan stamping pass groups tracks by the iOS client's own
// collapse identity (internal/dupes) and, per this policy, marks the
// non-winning copies of a duplicate group as not-served. Stamping and
// the stats surface ALWAYS run — the policy only decides what gets
// suppressed. Suppression changes what /v1/manifest, DLNA and smart
// mixes serve; it never deletes, moves or rewrites anything, and any
// row it un-suppresses re-surfaces to delta-syncing clients via an
// indexed_at bump.
type DuplicatesConfig struct {
	// Filter selects the suppression policy:
	//
	//   highest-quality  (default) suppress self-nested upload-accident
	//                    twins, same-format duplicates, and collapse
	//                    different-format groups to the highest-quality
	//                    member within each DSD/PCM domain. DSD and PCM
	//                    editions are NEVER cross-suppressed.
	//   same-format      suppress self-nested twins and same-format
	//                    duplicates only; cross-format groups serve all
	//                    members.
	//   off              suppress nothing (stats still computed).
	//
	// Empty resolves to highest-quality. Hot-applied: the admin settings
	// PATCH re-runs the stamping pass, no restart needed.
	Filter string `yaml:"filter,omitempty"`
}

// Canonical duplicates.filter values (the config vocabulary; internal/
// dupes.FilterMode carries the same literals, lockstep-tested from
// cmd/bridge which imports both).
const (
	DuplicatesFilterOff            = "off"
	DuplicatesFilterSameFormat     = "same-format"
	DuplicatesFilterHighestQuality = "highest-quality"
)

// EffectiveFilter resolves the configured policy, applying the
// highest-quality default for empty values and rejecting unknowns (the
// TailscaleMode.EffectiveMode shape: tolerant of case/whitespace, and an
// error that names the words the field takes and never the value).
func (d DuplicatesConfig) EffectiveFilter() (string, error) {
	v := strings.ToLower(strings.TrimSpace(d.Filter))
	switch v {
	case "", DuplicatesFilterHighestQuality:
		return DuplicatesFilterHighestQuality, nil
	case DuplicatesFilterSameFormat:
		return DuplicatesFilterSameFormat, nil
	case DuplicatesFilterOff:
		return DuplicatesFilterOff, nil
	}
	return "", errors.New("duplicates.filter: that value is not highest-quality, same-format or off")
}

// SmartPlaylistsConfig governs the optional server-side smart/dynamic
// playlist generator (Heavy Rotation, Auto Mix, Forgotten Favorites,
// time-of-day, Daily Mix, The Finish Line). On by default since 0.2.0
// (Enabled, below); `enabled: false` here turns it off. Composes with the
// analysis + history features it draws from: the listening families work
// from playback history alone, while the harmonic Auto Mix + Daily Mix
// discovery self-omit unless `analysis.enabled` is on (the generator gates
// them internally). Results are precomputed on a daily cadence into the
// `smart_playlists` cache table and served by GET /v1/smart-playlists.
type SmartPlaylistsConfig struct {
	// Enabled is the master toggle. Default ON — nil means on; only an
	// explicit `enabled: false` turns it off.
	//
	// The only shipped default flipped by the settings consolidation,
	// and the reasoning is what kept the others where they are. This
	// one costs nothing an operator has to plan for: it is pure SQL
	// over the manifest the bridge already maintains, needs no external
	// toolchain, opens no endpoint, and writes one small table on a
	// daily cadence. Off-by-default just meant a permanently empty
	// Smart Mixes section in both clients, which reads as a broken
	// feature rather than an unconfigured one.
	//
	// Deliberately NOT flipped, and why — because each of these
	// commits the operator to something they should choose:
	//
	//   upscale.enabled       shells out to sox and writes GB of variants
	//   analysis.enabled      needs sox; starts CPU-heavy background work
	//   autoOptimize.enabled  writes GB of variants
	//   fingerprint.enabled   needs fpcalc AND a third-party API key
	//   atlas.enabled         opens two request-serving endpoints
	//   libraryWatch.enabled  cheap, but an inotify budget is a real
	//                         resource on Linux, and the periodic scan
	//                         already covers correctness
	//
	// All of them are surfaced with their live prerequisite state next
	// to the toggle instead, which is the actual fix for "the feature
	// looks broken": discoverability, not a value change.
	//
	// Pointer so absent-means-on can be distinguished from an explicit
	// false, the same shape upscale.optimizeEnabled uses. Read through
	// EffectiveEnabled, never directly.
	Enabled *bool `yaml:"enabled,omitempty"`

	// RegenerateIntervalSec is the background-regeneration cadence. Zero
	// (the default) resolves to 24h — these families move on a daily scale
	// (Heavy Rotation / Daily Mix are day-cadence concepts), and a daily
	// snapshot keeps GET /v1/smart-playlists a single fast cache read while
	// staying stable within the day so the homepage doesn't reshuffle.
	RegenerateIntervalSec int `yaml:"regenerateIntervalSec,omitempty"`
}

// EffectiveEnabled resolves the nil-means-ON default. Every reader must
// go through this rather than touching Enabled — a bare nil check reads
// as "off" and would silently restore the old default.
func (c SmartPlaylistsConfig) EffectiveEnabled() bool {
	if c.Enabled == nil {
		return true
	}
	return *c.Enabled
}

// EffectiveRegenerateInterval resolves the regeneration cadence, defaulting
// to 24h when the YAML field is zero.
func (c SmartPlaylistsConfig) EffectiveRegenerateInterval() time.Duration {
	if c.RegenerateIntervalSec > 0 {
		return time.Duration(c.RegenerateIntervalSec) * time.Second
	}
	return 24 * time.Hour
}

// defaultVariantsSubdir mirrors transcode.OutputDirSubdir. Kept as
// a duplicated constant to avoid a config → transcode import; both
// values MUST stay in lockstep. Validated by a same-package test
// that asserts the string matches transcode.OutputDirSubdir's
// observable behaviour (`OutputDirFor("a") == filepath.Join("a", defaultVariantsSubdir)`).
const defaultVariantsSubdir = "transcoded"

// LibraryWatchConfig governs the optional fsnotify-based
// instant-update watcher. Off by default — the periodic scan
// (ScanIntervalSec) remains the safety net in either case. Power
// users with local-disk libraries flip this on to get
// Roon/Plex-style "drop a file in, it appears" responsiveness;
// NAS / spinning-disk users keep the periodic-only path so a
// flapping server can't trigger a thrash of incremental scans.
//
// Linux deployments with very large libraries should also raise
// `fs.inotify.max_user_watches` — `bridge doctor` warns when the
// kernel limit looks too low for the configured roots. On macOS the
// watcher holds an open file for every watched folder and every file
// in one (kqueue), so it takes at most half of the bridge's open-file
// limit (a quarter of the system's), stays off for a library that
// needs more, and stops when the library grows past that; `bridge
// doctor` warns before either.
type LibraryWatchConfig struct {
	// Enabled is the master toggle. Default false.
	Enabled bool `yaml:"enabled,omitempty"`
	// DebounceSeconds is the per-directory event coalesce window.
	// 10 seconds is the documented default — long enough that a
	// large-folder copy doesn't trigger a scan-per-file storm,
	// short enough that the perceived "instant" feel survives.
	// Zero or omitted → DefaultLibraryWatchDebounceSeconds.
	DebounceSeconds int `yaml:"debounceSeconds,omitempty"`
}

// EffectiveDebounceSeconds resolves the runtime debounce window
// from the YAML field. Centralised so the watcher and the
// doctor check can't disagree.
func (l LibraryWatchConfig) EffectiveDebounceSeconds() int {
	if l.DebounceSeconds <= 0 {
		return DefaultLibraryWatchDebounceSeconds
	}
	return l.DebounceSeconds
}

// BackupConfig configures the periodic state-snapshot ticker that
// `bridge serve` runs alongside the manifest scanner. The CLI
// `bridge backup` / `bridge restore` work regardless of this section.
// IntervalHours governs the in-process automatic schedule alone; Keep is
// the retention every snapshot's prune applies: the ticker's, the
// console's unless its create request names its own keep, and `bridge
// backup`'s unless its --keep is given (backlog B1035).
//
// Default state (section absent): IntervalHours=24, Keep=7 (one
// snapshot per day, a week retained). Setting `intervalHours: 0`
// explicitly disables the periodic ticker, its startup snapshot and its
// prune included (it took both at every boot until 2026-10-02, backlog
// B209); the operator can still snapshot on-demand via the CLI or the
// admin console. To preserve
// the "omitted vs explicit-zero" distinction across YAML round-trips,
// `IntervalHours` is a `*int` — nil means "absent, use default", a
// pointer to 0 means "explicitly disabled".
type BackupConfig struct {
	// IntervalHours is the cadence for automatic snapshots.
	// nil/omitted → DefaultBackupIntervalHours.
	// 0 → disabled.
	// >0 → cadence in hours (negative values rejected at Validate).
	IntervalHours *int `yaml:"intervalHours,omitempty"`

	// Keep is N: each snapshot's prune keeps the newest N and what recovery
	// needs, and deletes the older rest (bridge backup's --keep, or the
	// console's create request's own keep, where given, in its place). A
	// NEGATIVE value (e.g. `keep: -1`) deletes no snapshot by count, though a
	// prune that runs still sweeps orphaned folders — the operator
	// manages backup-disk usage by hand in that case (a negative value
	// won't trip Validate).
	//
	// Zero or an omitted `backup` section BOTH fall back to
	// DefaultBackupKeep: `keep,omitempty` can't distinguish "absent" from
	// "explicit 0", and EffectiveKeep() maps zero to the default. So
	// `keep: 0` does NOT stop deletion by count — use `keep: -1` for that.
	Keep int `yaml:"keep,omitempty"`
}

// EffectiveIntervalHours resolves the runtime cadence from the
// pointer-typed config field. Caller code uses this rather than
// dereferencing IntervalHours directly so the nil-vs-zero contract
// stays in one place.
func (b BackupConfig) EffectiveIntervalHours() int {
	if b.IntervalHours == nil {
		return DefaultBackupIntervalHours
	}
	return *b.IntervalHours
}

// EffectiveKeep returns the rotation count to apply after each
// snapshot, `bridge backup`'s without --keep included. Mirrors
// EffectiveIntervalHours so call sites have one helper per field.
func (b BackupConfig) EffectiveKeep() int {
	if b.Keep == 0 {
		return DefaultBackupKeep
	}
	return b.Keep
}

// UpdateConfig configures the update check and the Phase C opt-in
// auto-installer. The safeties from Phase B (stream-active gate, signature
// verification, rollback marker) ALWAYS apply — these toggles only decide
// whether the bridge asks for a newer release at all, whether auto-install is
// attempted, and within what time window.
//
// checkEnabled is the off switch for the update check (backlog B761). On,
// the default, the bridge asks the GitHub releases API for the latest release
// once at its start and then once every checkIntervalHours (6 h by default),
// one request each, carrying a User-Agent that names the bridge's version, and
// "Check now" asks once more. False, it asks nothing: no scheduled check, none
// at the start, no "Check now", and no new install, by hand or automatic, of a
// release a check found before; autoInstall keeps its setting and is
// suspended. Status, every rollback (the console's and a start's) and the
// install's own probation and confirmation go on. A swap already past its
// decision still finishes, and a restart the auto-installer deferred after its
// swap still fires once no download is in flight, inside the quiet hours,
// asking GitHub nothing. The console's save is the one change the running
// service takes at once; it reads this key and the variable again only at its
// next start. Only an explicit false is written, since a release from before
// the key refuses a file that names it: the console's save of on writes no
// key, its save of off is refused while an install on probation would roll
// back to such a release (updater.ChecksOffRefused), and a writer outside the
// live holder (Edit, the DAC bind) writes the file's own value, never this
// process's variable (KeepFiledSwitches; B761's round 3). An install's
// decision and the console's save of off take the install marker's lock, so
// the off lands before the decision or after the swap.
// BRIDGE_UPDATE_CHECK_ENABLED reads as the key does, and a value that
// reads as neither on nor off is off. `bridge update` reads the same file and
// variable through the same loader as it starts, and both again as its
// install begins and at its decision, so an off set only in the service's
// environment (a unit or compose file) must be in the shell's too for the CLI
// to refuse.
//
// Default state: CheckEnabled on, AutoInstall=false (operator-triggered
// only). The admin Settings UI exposes these for hand-edit; YAML-direct edits
// are also supported.
type UpdateConfig struct {
	// CheckEnabled turns the update check on or off. Nil (the default) and
	// true are on; only an explicit false stops it. A pointer so an absent key
	// is told apart from an explicit false, the shape EnrichConfig.Enabled
	// has. Read through EffectiveCheckEnabled, never directly.
	CheckEnabled *bool `yaml:"checkEnabled,omitempty"`

	// AutoInstall enables the poll-loop's automatic install attempt.
	// Off by default — the operator must opt in. Even when on, the
	// stream-active gate refuses if any /v1/download is in flight,
	// and quiet-hours (when set) restrict to the configured window.
	AutoInstall bool `yaml:"autoInstall,omitempty"`

	// QuietHours restricts auto-install to a daily window in
	// "HH:MM-HH:MM" form using the server's local time. Empty means
	// "any time". The window may wrap midnight (e.g.
	// "23:00-06:00") — see config_test.go for the wrap-around test
	// matrix. Any-clock format that fails to parse rejects at
	// Validate time so a bad config doesn't silently disable the
	// auto-installer.
	QuietHours string `yaml:"quietHours,omitempty"`

	// CheckIntervalHours overrides the default poll cadence (6 h).
	// Operator-tunable for installations on metered or rate-limited
	// uplinks. Values below 1h are clamped at runtime by the updater.
	// Zero = use the package default.
	CheckIntervalHours int `yaml:"checkIntervalHours,omitempty"`
}

// EffectiveCheckEnabled resolves CheckEnabled's nil-means-on default:
// whether the bridge checks for updates and installs a new release. Every
// reader goes through it, since a bare nil check would read a config that
// says nothing as off.
func (u UpdateConfig) EffectiveCheckEnabled() bool {
	return u.CheckEnabled == nil || *u.CheckEnabled
}

// Defaults applied when a field is absent or zero-valued.
const (
	DefaultListenAddress = ":7788"
	DefaultAdminAddress  = "127.0.0.1:7789"
	DefaultDataDir       = "./data"
	// DefaultScanIntervalSec is 6h, not 1h. A 50k-track library on
	// mechanical NAS with the prior 1h cadence spun the disks every
	// hour preventing idle spindown — operator-facing wear hazard.
	// Operators with quiet libraries should set this higher; admin
	// console exposes on-demand triggers for ad-hoc rescans.
	// fsnotify integration would let us drop this further but has
	// cross-platform pitfalls (Windows path semantics, recursive
	// watch fan-out on large libraries) and deserves its own design
	// pass (PR #N).
	DefaultScanIntervalSec     = 21600
	DefaultLibraryName         = "1-bit Bridge"
	DefaultBackupIntervalHours = 24

	// DefaultDeleteAfterMissingScans is the grace period before the
	// scanner deletes a row that's been missing from successive scans.
	// 3 is a balance: short enough that a user-deleted track disappears
	// from search inside a typical day's rescan cadence (6h × 3 = 18h),
	// long enough to absorb the silent-empty-enumeration failure modes
	// network mounts produce occasionally. Operators on local-disk-only
	// deployments can override to 1 to preserve pre-resilience behaviour.
	DefaultDeleteAfterMissingScans = 3

	// DefaultManifestRequestsPerMinute / DefaultManifestBurst configure
	// the per-token /v1/manifest rate limit. 6 rpm + 3 burst lets the
	// first three calls fire instant (typical paginated scan: pull
	// page, process, pull next) and then paces the steady state at one
	// call every ~10 s. Tuned for the realistic worst case — an iOS
	// client doing a full-manifest re-pull after a long offline window
	// where it caches nothing on disk. Operators with bursty traffic
	// can raise; operators tightening defence-in-depth can lower.
	// Setting RequestsPerMinute to a negative value (or zero with
	// burst > 0) disables the limit entirely — see manifestRateLimiter.
	DefaultManifestRequestsPerMinute = 6
	DefaultManifestBurst             = 3

	// DefaultWriteRequestsPerMinute / DefaultWriteBurst configure the
	// per-token bucket on every MUTATING /v1 route.
	//
	// Deliberately generous, and the burst is the number that matters.
	// iOS surfaces a 429 as a transport error and does NOT retry — that
	// is why the manifest limiter exempts paginated pulls — so a bucket
	// sized too tight does not slow a sync down, it BREAKS it. The
	// traffic shape being absorbed is a burst, not a rate: a device
	// coming back from a long offline window pushes every dirty playlist
	// at once, then goes quiet. 300 covers a library with far more dirty
	// playlists than any real one has; 120/min sustained still bounds a
	// runaway client roughly two orders of magnitude below what an
	// unlimited route allows, which is the whole point.
	//
	// Sizing lesson worth keeping: "10 per second with a burst of 10"
	// fails a client that fires 50 requests in two seconds and then goes
	// silent, while "2 per second with a burst of 300" passes it and
	// still bounds abuse. Raise the burst before raising the rate.
	DefaultWriteRequestsPerMinute = 120
	DefaultWriteBurst             = 300

	// DefaultSearchRequestsPerMinute / DefaultSearchBurst bound
	// GET /v1/search, the one route a client calls per keystroke.
	//
	// A person types perhaps 5 characters a second at peak and a debounced
	// client sends far fewer, so 600/min (10/s) sustained with a burst of
	// 120 is well clear of any human — while a client stuck in a retry
	// loop is bounded rather than free to hammer an FTS scan. Its own
	// bucket rather than the write one: sharing would let typing consume
	// the budget a playlist push needs.
	DefaultSearchRequestsPerMinute = 600
	DefaultSearchBurst             = 120
	DefaultBackupKeep              = 7
	// DefaultLibraryWatchDebounceSeconds is the per-directory
	// event coalesce window when fsnotify-based watching is on.
	// 10 seconds matches the documented default and is long
	// enough that a large-folder copy doesn't trigger a scan-
	// per-file storm.
	DefaultLibraryWatchDebounceSeconds = 10
	// DefaultUpscaleQueueCap bounds the pending-job channel of the
	// long-lived transcode worker pool inside `bridge serve`. 5000
	// covers 2-3 average user libraries; smaller deployments stay
	// well under the cap, the user-spam-the-button case bounces
	// against a clean 503 instead of exhausting memory.
	DefaultUpscaleQueueCap = 5000
	// DefaultAnalysisQueueCap bounds the pending-job channel of the
	// offline audio-analysis worker pool. Same shape + rationale as
	// DefaultUpscaleQueueCap — a whole-library `bridge analyze` enqueue
	// bounces against a clean rejection rather than exhausting memory.
	DefaultAnalysisQueueCap = 5000
	// DefaultFingerprintMaxPerRun bounds how many tracks one fingerprint sweep
	// processes. Unlike the queue caps above this is a BLAST-RADIUS bound, not
	// a memory bound: each candidate pulls a whole file through the library
	// mount, so an unbounded first pass over a large backlog is a long burst
	// of reads. 500 turns that into a bounded chunk that repeats per sweep.
	DefaultFingerprintMaxPerRun = 500
	// DefaultFingerprintLengthSeconds mirrors acoustid.DefaultLengthSeconds.
	// Duplicated rather than imported because internal/config must not depend
	// on a feature package; the acoustid package is the source of truth and
	// the two are pinned equal by a test.
	DefaultFingerprintLengthSeconds = 120
	// DefaultFingerprintSweepHours is the sweep cadence. Slower than the
	// scan interval by design: the candidate set only changes when enrichment
	// gives up on a track, which happens at scan/enrich speed, not faster.
	DefaultFingerprintSweepHours = 6
	// DefaultBootstrapTargetRate is the integer Hz value used to seed
	// scan_state.upscale_target_hz on first run when the YAML field
	// is unset or "auto". 192000 covers most 44.1- and 48-family
	// sources without resampling artifacts; admin Settings can edit
	// at runtime via the v1.3 Library Inspector. Per
	// `UpscaleConfig.EffectiveBootstrapTargetRate`.
	DefaultBootstrapTargetRate = 192000
)

// Load parses a bridge.yaml file, fills defaults, resolves relative paths
// against the config file's directory, and validates. A returned *Config is
// ready to hand to downstream subsystems.
func Load(path string) (*Config, error) {
	cfg, _, err := LoadFile(path)
	return cfg, err
}

// LoadFile is Load, and the bytes it read: what serve hands its live config
// holder (RuntimeConfig.RecordFile), so that a console save can tell what
// another writer changed in the file since serve read it, setting by setting
// (backlog B535). A name that is a symbolic link to no file says so, and what
// to do, as a turn of the file's lock refuses it.
func LoadFile(path string) (*Config, []byte, error) {
	data, err := readConfigFile(path)
	if err != nil {
		return nil, nil, err
	}
	cfg, err := loadData(path, data)
	if err != nil {
		return nil, nil, err
	}
	return cfg, data, nil
}

// readConfigFile is LoadFile's read of the config file at path, by its name:
// a name that is a symbolic link to no file says so, and what to do.
func readConfigFile(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if info, lerr := os.Lstat(path); errors.Is(err, fs.ErrNotExist) && lerr == nil && info.Mode()&fs.ModeSymlink != 0 {
			err = &linkToNothingError{path: path, err: err}
		}
		return nil, fmt.Errorf("read config %q: %w", path, err)
	}
	return data, nil
}

// ReadConfigBytes is Load's read of the config file at path alone
// (readConfigFile): a failure names path and keeps its cause, and a name that
// is a symbolic link to no file says so, and what to do. bridge doctor reads
// its config through it once and loads those bytes (LoadBytes) as the work it
// keys by them (backlog B1172).
func ReadConfigBytes(path string) ([]byte, error) { return readConfigFile(path) }

// LoadBytes is Load over data, the bytes read from path: it reads no file, and
// resolves the config's relative paths against the directory of path, as Load
// does.
func LoadBytes(path string, data []byte) (*Config, error) { return loadData(path, data) }

// readConfigTarget is the boot read of the config named path through target,
// the file its name was resolved to just before: a failure is said as
// LoadFile says it, of the name as given, never of the file it resolved to.
func readConfigTarget(path, target string) ([]byte, error) {
	data, err := os.ReadFile(target)
	if err != nil {
		var pe *fs.PathError
		if errors.As(err, &pe) {
			err = &fs.PathError{Op: pe.Op, Path: path, Err: pe.Err}
		}
		return nil, fmt.Errorf("read config %q: %w", path, err)
	}
	return data, nil
}

// bootReads is how many times LoadFileAt reads a config whose name it cannot
// say opened one file across a read, before it decides.
const bootReads = 3

// BootFile is the file serve's boot read of the config read (LoadFileAt),
// which serve tells its live holder with the bytes (RuntimeConfig.RecordFile):
// the file the config's name opened for that read, as a turn of the file's
// lock resolves it (ResolveFile), or no file, where the name could be
// resolved at none of the reads. Only LoadFileAt makes one, so a file is
// never "", and a holder told no file keeps that state apart.
type BootFile struct {
	// target is the file the answered read was of, and resolved whether
	// there is one.
	target   string
	resolved bool
}

// File is the file the boot read was of, and whether there is one: "" and
// false for a boot read that resolved the name at none of its reads. Serve
// keeps the data dir's record beside it (backlog B651), as the holder saves
// into it: never beside the file the name opens by then.
func (f BootFile) File() (string, bool) { return f.target, f.resolved }

// LoadFileAt is LoadFile, and the file it read: what serve tells its live
// config holder with the bytes (RuntimeConfig.RecordFile). The name is
// resolved just before each read, as a turn of the file's lock resolves it
// (ResolveFile), the file it resolved to is read, never the name again, and
// the name is resolved once more just after the read. A read is answered,
// with that file, when both resolutions agree; the file the name opens then
// being unreadable, or not there, is the read's error, said of the name as
// given. A read across which the two differ, or the name resolved on one side
// alone, is made again, up to bootReads times in all, and a name that never
// resolved alike on both sides of one is a *NameMovingError: a link on its
// way was being repointed, and no read can be said to be of the file the name
// opens. A name resolved at neither side of any of the reads (a resolution
// that fails for good) is read through the name, and the last of those reads
// is answered with no file, which the holder saves into no file from
// (BootUnresolvedError). A read through the name that fails is its error at
// once (a link to no file says what to do). The config's relative paths
// resolve against the directory Load takes from path, never the file's,
// whichever read is answered.
func LoadFileAt(path string) (cfg *Config, raw []byte, file BootFile, err error) {
	return loadFileAt(path, bootHooks{})
}

// bootHooks are what a test runs inside LoadFileAt's reads, at each of them:
// beforeRead once the name has been resolved and before the file is read,
// afterRead once the read has returned. A nil hook runs nothing.
type bootHooks struct {
	beforeRead, afterRead func()
}

// loadFileAt is LoadFileAt, running hooks around each read: the windows a
// test repoints a link in.
func loadFileAt(path string, hooks bootHooks) (*Config, []byte, BootFile, error) {
	var byName []byte
	unresolved := 0
	for range bootReads {
		before, beforeErr := resolveBootFile(path)
		if hooks.beforeRead != nil {
			hooks.beforeRead()
		}
		var raw []byte
		var readErr error
		if beforeErr == nil {
			raw, readErr = readConfigTarget(path, before)
		} else {
			raw, readErr = readConfigFile(path)
		}
		if hooks.afterRead != nil {
			hooks.afterRead()
		}
		after, afterErr := resolveBootFile(path)
		switch {
		case beforeErr == nil && afterErr == nil && after == before:
			if readErr != nil {
				return nil, nil, BootFile{}, readErr
			}
			cfg, err := loadData(path, raw)
			if err != nil {
				return nil, nil, BootFile{}, err
			}
			return cfg, raw, BootFile{target: before, resolved: true}, nil
		case beforeErr != nil && afterErr != nil:
			if readErr != nil {
				return nil, nil, BootFile{}, readErr
			}
			byName = raw
			unresolved++
		}
	}
	if unresolved == bootReads {
		cfg, err := loadData(path, byName)
		if err != nil {
			return nil, nil, BootFile{}, err
		}
		return cfg, byName, BootFile{}, nil
	}
	return nil, nil, BootFile{}, &NameMovingError{Path: path, Reads: bootReads}
}

// resolveBootFile is how LoadFileAt resolves the config's name around each
// read: ResolveFile, as a turn of the file's lock resolves it.
// SetBootResolveForTest replaces it.
var resolveBootFile = ResolveFile

// SetBootResolveForTest makes LoadFileAt resolve the config's name through
// fn, and returns what puts the resolution before it back: a test makes the
// name unresolvable for serve's boot read alone, the turns of the file's lock
// resolving it as they do. Tests only, and process-global: a test that sets
// it does not call t.Parallel, and puts it back once every boot read it
// started has returned.
func SetBootResolveForTest(fn func(path string) (string, error)) (restore func()) {
	prev := resolveBootFile
	resolveBootFile = fn
	return func() { resolveBootFile = prev }
}

// loadData is Load over the bytes it read from path.
func loadData(path string, data []byte) (*Config, error) {
	var cfg Config
	// Unknown keys refused, and a whole number written as a fraction
	// refused as a word there is (DecodeFile, backlog B528).
	if err := DecodeFile(data, &cfg); err != nil {
		// Without the file's text: yaml.v3 quotes what it cannot decode,
		// and that is often a password or a serial on the wrong line.
		reason := ValueFreeYAMLError(err)
		return nil, &RefusedError{err: fmt.Errorf("parse config %q: %w", path, reason), reason: reason}
	}
	// The adminLANAddress key as the bytes hold it, before any variable
	// (backlog B989): DecodeFile took the bytes, so LANKeyOf does too.
	if key, err := LANKeyOf(data); err == nil {
		cfg.fileLANKey = key
	}
	cfg.filedStagingDir = cfg.Upload.StagingDir
	cfg.filedLibraryLimitFile = cfg.Upload.LibraryLimitFile
	cfg.filedCloudCopy = cfg.CloudCopy.clone()
	cfg.filedReceiver = cfg.Upload.Receiver
	cfg.filedReceiverProof = cfg.Upload.ReceiverProofFile
	cfg.filedReceiverBacklog = cfg.Upload.ReceiverMaxBacklogBytes
	cfg.applyDefaults()
	cfg.applyEnvOverrides()
	absPath, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("abs config path %q: %w", path, err)
	}
	cfg.resolvePaths(filepath.Dir(absPath))
	cfg.filedStagingAt = ResolvePath(filepath.Dir(absPath), cfg.filedStagingDir)
	// NormalizeAndValidate, not bare Validate: the canonicalisation
	// (enrich base URLs, autocert domain, customEndpoints prune) is part
	// of what "loaded config" means to every downstream consumer. `cfg` is
	// local to this call, so the in-place rewrite is safe.
	if err := cfg.NormalizeAndValidate(); err != nil {
		return nil, &RefusedError{err: err, reason: err}
	}
	return &cfg, nil
}

// applyEnvOverrides lets a deployment override the YAML for the
// fields a Docker / Kubernetes / homelab operator typically wants
// to inject at runtime without rewriting the config file. Env
// wins over yaml; unset env = no change. Documented precedence:
// env > yaml > defaults.
//
// Why this exists: a `bridge serve` running inside a container
// has the binary baked in but `bridge.yaml` is the moving piece
// — bind addresses depend on the host's port-forward layout, the
// data dir is the persistent volume, and library roots are the
// bind-mounted music shares. Patching a YAML inside an image at
// runtime is doable but ugly; env overrides are the idiomatic
// container-config knob.
//
// Recognised variables (all optional):
//
//	BRIDGE_LISTEN_ADDRESS  — overrides ListenAddress
//	BRIDGE_ADMIN_ADDRESS   — overrides AdminAddress
//	BRIDGE_DATA_DIR        — overrides DataDir
//	BRIDGE_LIBRARY_NAME    — overrides LibraryName
//	BRIDGE_MUSICBRAINZ_BASE_URL — overrides Enrich.MusicBrainzBaseURL
//	BRIDGE_COVERART_BASE_URL    — overrides Enrich.CoverArtBaseURL
//	BRIDGE_LIBRARY_ROOTS   — OS-native-PATH-separated; overrides
//	                         LibraryRoots. POSIX uses `:`,
//	                         Windows uses `;` so drive-letter
//	                         paths (`C:\Music`) aren't corrupted.
//
// Path-typed values (DataDir, LibraryRoots) still go through
// `resolvePaths` afterwards so a relative path inherits the same
// "relative-to-config-dir" semantics as a YAML field.
func (c *Config) applyDefaults() { c.applyDefaultsAs(true) }

// applyDefaultsAs is applyDefaults, saying the one default it gives with a
// word (public mode's tailscale.mode) only where warn: the live holder reads
// a file's settings, and the file a save would write, without one (backlog
// B535).
func (c *Config) applyDefaultsAs(warn bool) {
	if c.ListenAddress == "" {
		c.ListenAddress = DefaultListenAddress
	}
	// AdminAddress defaults to loopback ONLY in loopback mode. In
	// public mode the operator must explicitly configure the bind
	// (e.g. `0.0.0.0:7789` or a private-interface IP behind a
	// reverse proxy) — silently defaulting to loopback in public
	// mode would leave the admin console unreachable from outside
	// the host and the operator would have a broken setup with no
	// clear breadcrumb. Validate refuses public+empty-adminAddress.
	if c.AdminAddress == "" && !c.IsPublic() {
		c.AdminAddress = DefaultAdminAddress
	}
	// Tailscale mode posture default: public-mode VPS deployments
	// typically don't have Tailscale installed; defaulting to
	// "cli" would spawn fork-execs of a missing binary every 30 s
	// on the /v1/health hot path (see PR #95 cache). Default to
	// "disabled" in public mode + warn at load so the operator
	// sees the explicit-default-applied breadcrumb. Loopback
	// installs keep the historical "cli" default (empty Mode
	// resolves to TailscaleModeCLI in EffectiveMode).
	if strings.TrimSpace(c.Tailscale.Mode) == "" && c.IsPublic() {
		c.Tailscale.Mode = string(TailscaleModeDisabled)
		if warn {
			validateLogger.Warn("tailscale.mode defaulted to disabled in public mode (no implicit CLI probe on the public bridge)")
		}
	}
	if c.DataDir == "" {
		c.DataDir = DefaultDataDir
	}
	if c.ScanIntervalSec == 0 {
		c.ScanIntervalSec = DefaultScanIntervalSec
	}
	// LibraryName's default is Normalize's, not this function's: it has to
	// follow the env overrides and a trim (see the comment there).
	if c.Scanner.DeleteAfterMissingScans <= 0 {
		c.Scanner.DeleteAfterMissingScans = DefaultDeleteAfterMissingScans
	}
	// Limits section: pointer-typed RequestsPerMinute / Burst preserve
	// the "omitted vs explicit-zero" distinction at YAML-round-trip
	// time, so an operator who writes `requestsPerMinute: 0` genuinely
	// disables the limiter (matches PROTOCOL.md). Defaults are returned
	// by the EffectiveRPM / EffectiveBurst helpers; applyDefaults
	// intentionally leaves the raw fields untouched so a Save+Load
	// round-trip preserves operator intent (same convention as
	// Backup.IntervalHours).

	// Backup section: pointer-typed IntervalHours preserves the
	// "omitted vs explicit-zero" distinction at YAML-round-trip
	// time, so an operator who writes `intervalHours: 0` genuinely
	// disables the ticker (matches the PROTOCOL.md spec). Defaults
	// are returned by the EffectiveIntervalHours / EffectiveKeep
	// helpers — applyDefaults intentionally leaves the raw fields
	// untouched so a Save+Load round-trip preserves operator intent.
}

func (c *Config) resolvePaths(baseDir string) {
	// A relative path resolves against the config file's directory via
	// filepath.Join (which also Cleans). An ABSOLUTE path used to be stored
	// verbatim — so a literal "/music/../private" survived intact, a poor
	// basis for the prefix/containment checks the fs resolver + variantsDir
	// guard rely on. ResolvePath Cleans the absolute branch too so both
	// forms land canonicalised.
	for i, r := range c.LibraryRoots {
		c.LibraryRoots[i] = ResolvePath(baseDir, r)
	}
	c.DataDir = ResolvePath(baseDir, c.DataDir)
	c.TLSCertPath = ResolvePath(baseDir, c.TLSCertPath)
	c.TLSKeyPath = ResolvePath(baseDir, c.TLSKeyPath)
	// Autocert cache dir follows the same config-relative path
	// contract as the other on-disk paths above. Without this,
	// a relative `autocert.cacheDir: "acme-cache"` would resolve
	// against the process CWD, which (a) creates a different
	// ACME cache location every time the bridge is launched
	// from a different shell, and (b) forces LE to re-issue
	// against rate-limit quota (CodeRabbit Major on PR #293).
	c.Autocert.CacheDir = ResolvePath(baseDir, c.Autocert.CacheDir)
	// Variants dir was the one on-disk path field left uncanonicalised,
	// so a trailing separator survived into JobSpec.OutputDir. Sidecar
	// paths are built with filepath.Join (which Cleans), so the
	// stderr-redaction pass then searched for `<dir>//` and matched
	// nothing — leaking the absolute host path into the persisted job
	// error and the SSE payload. Cleaning here fixes it at the source;
	// redactSoxErr also trims defensively, since the admin hot-patch
	// route can set this field without going through Load().
	c.Upscale.VariantsDir = ResolvePath(baseDir, c.Upscale.VariantsDir)
	c.Upscale.TempDir = ResolvePath(baseDir, c.Upscale.TempDir)
	c.Upload.StagingDir = ResolvePath(baseDir, c.Upload.StagingDir)
	c.Upload.LibraryLimitFile = ResolvePath(baseDir, c.Upload.LibraryLimitFile)
	// The one path that is not resolved: serve refuses a relative one
	// (CheckUploadReceiverProof), since the program that writes the document
	// has a folder of its own to resolve it in (backlog B2023).
	if filepath.IsAbs(c.Upload.ReceiverProofFile) {
		c.Upload.ReceiverProofFile = filepath.Clean(c.Upload.ReceiverProofFile)
	}
	// Direct media's paths (backlog B1004), so a variable's relative or
	// unclean path resolves and cleans as the file's does, and libraryRoot
	// compares with libraryRoots as both are written here.
	c.DirectMedia.LibraryRoot = ResolvePath(baseDir, c.DirectMedia.LibraryRoot)
	c.DirectMedia.StateDir = ResolvePath(baseDir, c.DirectMedia.StateDir)
	c.DirectMedia.MetricsSocket = ResolvePath(baseDir, c.DirectMedia.MetricsSocket)
	c.DirectMedia.SignerSocket = ResolvePath(baseDir, c.DirectMedia.SignerSocket)
}

// ResolvePath canonicalises a single config path against baseDir: an empty
// value stays empty (it must NOT become ".", which filepath.Clean("") would
// return), an absolute path is Cleaned in place, and a relative path resolves
// against baseDir via filepath.Join (which Cleans). Shared by resolvePaths so
// every scalar on-disk path field gets identical treatment, and exported for
// `bridge init`'s rewrite, which reads the paths it keeps from the file as
// written and must resolve them as Load does.
func ResolvePath(baseDir, p string) string {
	if p == "" {
		return ""
	}
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(baseDir, p)
}

// normalizeBaseURL trims surrounding whitespace and any trailing slash from
// an optional enrich override base URL, and validates that a non-empty value
// is an absolute http(s) URL. Empty stays empty (the enrich client falls back
// to its public default). Trimming the trailing slash prevents double-slash
// request paths (e.g. "https://host/ws/2/" + "/release/..." → "...//release").
//
// The refusal names the value by its field, scheme and host alone
// (urlFieldForLog), never the value (backlog B54). It stops the bridge from
// starting and is printed to its log, by `bridge doctor` and in the
// console's settings response, and a base URL may carry a mirror's password
// or token (net/http sends a URL's userinfo as Basic auth). It quoted the
// value whole until B54.
func normalizeBaseURL(field, raw string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", nil
	}
	v = strings.TrimRight(v, "/")
	u, err := url.Parse(v)
	if err != nil || !u.IsAbs() || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", fmt.Errorf("%s: must be an absolute http(s) URL (http(s)://host[:port][/path])",
			urlFieldForLog(field, v))
	}
	return v, nil
}

// NormalizeEnrichBaseURL is Load's own check of an enrich base URL, raw
// written for field (enrich.musicbrainzBaseURL or enrich.coverArtBaseURL),
// and the form Load keeps it in (normalizeBaseURL): trimmed, with no trailing
// slash, "" for an empty one, and Load's refusal for one that is not an
// absolute http(s) URL with a host, which names the value by its field, its
// scheme and its host alone. bridge init's rewrite keeps a base the config it
// replaces writes only where this takes it (backlog B761).
func NormalizeEnrichBaseURL(field, raw string) (string, error) {
	return normalizeBaseURL(field, raw)
}

// maxIntervalSeconds and maxIntervalHours cap the cadence + TTL config
// fields at one year, expressed in each field's own unit. Above this
// ceiling the `time.Duration(n) * time.Second` (or `* time.Hour`)
// conversion in the Effective* helpers overflows int64 and wraps to a
// NEGATIVE duration. A negative cadence panics time.NewTicker at startup —
// scanner.RunPeriodic plus the updater / backup / integrity / discovery
// tickers all feed a config interval straight into NewTicker — and a
// negative TTL inverts every freshness comparison. One year is orders of
// magnitude above any real cadence and keeps the product deep inside
// int64's range.
const (
	maxIntervalSeconds = 365 * 24 * 3600 // one year, in seconds
	maxIntervalHours   = 365 * 24        // one year, in hours
)

// TrimLibraryName trims a library name the way the app's pairing parser
// does before it accepts one: every rune strings.TrimSpace removes, and U+200B
// ZERO WIDTH SPACE, which Foundation's `.whitespacesAndNewlines` counts as
// whitespace and Go's unicode.IsSpace does not. Enumerated over every scalar
// on 2026-09-27, the two sets differ by that one. The parser refuses a
// pairing code whose name does not come back from its trim unchanged ("extra
// spaces in the name field") or is empty ("missing the name field"). Those
// are two of its four refusals: CheckLibraryName has the other two, so a name
// this returns unchanged and non-empty, and CheckLibraryName passes, is one
// it takes.
//
// One definition for every place that stores a name: Normalize, the
// console's settings PATCH, and `bridge init`.
func TrimLibraryName(s string) string {
	return strings.TrimFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || r == '\u200b'
	})
}

// MaxLibraryNameLength is the longest library name the bridge stores, in
// runes. The app's pairing parser refuses a pairing code whose name= is over
// 256 Characters (BridgePairingURL.maxNameLength: "Pairing code's name field
// is too long."), so a longer name gave a QR that did not pair. A Character
// is a grapheme cluster of one or more Unicode scalars, so 256 runes is at
// most 256 Characters on every iOS version, whatever Unicode tables it
// segments by; Go's standard library cannot count the app's way. A name of
// multi-scalar Characters (a flag is two, a family emoji seven) is capped
// sooner than the app would cap it, which is the direction that pairs.
const MaxLibraryNameLength = 256

// CheckLibraryName says why the app's pairing parser would refuse name, a name
// TrimLibraryName has already trimmed and that is not blank, or returns nil
// for one it takes. It refuses a name that is not valid UTF-8, which
// Foundation's URLComponents does not decode, so the app reports the field
// missing, and one over MaxLibraryNameLength runes.
//
// A name the operator TYPES is refused by it (the settings PATCH, `bridge
// init --name` and init's prompt). A name a config or the environment
// already holds is repaired instead (RepairLibraryName, in Normalize), since
// refusing it would stop a bridge from starting over a display name.
func CheckLibraryName(name string) error {
	if !utf8.ValidString(name) {
		return errors.New("must be valid UTF-8 (a pairing code with a name that is not does not pair)")
	}
	if n := utf8.RuneCountInString(name); n > MaxLibraryNameLength {
		return fmt.Errorf("must be at most %d characters, and this one has %d "+
			"(a pairing code with a longer name does not pair)", MaxLibraryNameLength, n)
	}
	return nil
}

// RepairLibraryName returns name as Normalize stores and serves it, but for
// the default: valid UTF-8, with U+FFFD for each run of bytes that are not;
// trimmed (TrimLibraryName); without its control characters
// (WithoutControlCharacters, backlog B744: a hand edit, BRIDGE_LIBRARY_NAME or
// a prior installation's name could hold them) and trimmed again; and, when
// longer than MaxLibraryNameLength runes, cut to that many and trimmed again,
// since a cut can end on a space. "" is a name that is blank once trimmed,
// which Normalize serves as DefaultLibraryName and `bridge init` treats as no
// name at all.
//
// What CheckLibraryName refuses a typed name for, this repairs in a name that
// is already stored, so what it returns always passes CheckLibraryName.
func RepairLibraryName(name string) string {
	name = TrimLibraryName(strings.ToValidUTF8(name, "\ufffd"))
	// Valid UTF-8 now, so the strip reads runes and replaces nothing.
	name = TrimLibraryName(WithoutControlCharacters(name))
	runes := 0
	for i := range name {
		if runes == MaxLibraryNameLength {
			return TrimLibraryName(name[:i])
		}
		runes++
	}
	return name
}

// WithoutControlCharacters is s without its control characters: the runes
// U+0000 to U+001F, U+007F and U+0080 to U+009F (backlog B744). They are read
// as runes, after decoding, never as bytes: "Ā" is the bytes C4 80 and "š"
// C5 A1, whose second bytes are the numbers of C1 controls and are none. A
// byte that is not UTF-8 decodes as U+FFFD (strings.Map), which is kept, so a
// caller that refuses such a name asks before it strips
// (CleanTypedLibraryName): stripped first, the name would be taken.
//
// The one definition every entry of the library name strips by (init's
// --name and its prompt, the console's settings save, RepairLibraryName for
// what loads, firstInstallName for the host's name) and the Bonjour instance
// too (mdns's sanitizeInstance).
func WithoutControlCharacters(s string) string {
	return strings.Map(func(r rune) rune {
		if isControlRune(r) {
			return -1
		}
		return r
	}, s)
}

// isControlRune reports whether r is one of the runes WithoutControlCharacters
// removes: C0, DEL and C1.
func isControlRune(r rune) bool {
	return r <= 0x1f || r == 0x7f || (r >= 0x80 && r <= 0x9f)
}

// CleanTypedLibraryName returns a library name the operator typed (init's
// --name and its prompt, the console's settings save) as it is stored, or why
// it is refused (backlog B744): trimmed (TrimLibraryName); refused when it is
// not UTF-8, first, since the strip maps runes and would take those bytes as
// U+FFFD; without its control characters (WithoutControlCharacters) and
// trimmed again; and refused when it is past MaxLibraryNameLength runes
// (CheckLibraryName). "" is a name blank once its controls are gone, which
// each entry answers by its own blank policy: init takes it for no name, the
// settings save refuses it. What it returns, RepairLibraryName returns
// unchanged, so a typed name is served after a restart as it was live.
func CleanTypedLibraryName(name string) (string, error) {
	name = TrimLibraryName(name)
	if !utf8.ValidString(name) {
		return "", CheckLibraryName(name)
	}
	name = TrimLibraryName(WithoutControlCharacters(name))
	if name == "" {
		return "", nil
	}
	if err := CheckLibraryName(name); err != nil {
		return "", err
	}
	return name, nil
}

// Normalize rewrites the fields whose canonical on-disk form differs from
// what an operator might reasonably type: the two enrich base URLs (trim
// whitespace + trailing slash), the autocert domain (the host it names,
// AutocertHost, in public mode and wherever autocert is enabled),
// customEndpoints (prune-and-warn to the entries that survive
// ValidateCustomEndpoints, each without a user name, password, path, query
// or fragment it carried, and a host that is not ASCII in its IDNA ASCII
// form, backlog B744), and the library name (RepairLibraryName, and
// DefaultLibraryName for a blank one). Idempotent — running it twice
// produces the same Config as running it once.
//
// It returns an error only for the malformed-input cases normalizeBaseURL
// rejects; every other rewrite is infallible. Validate re-checks those same
// base URLs, so a caller that skips Normalize still gets the error.
//
// ALL-OR-NOTHING: on error the receiver is left completely UNMODIFIED. The
// fallible step is ordered first and computes both of its values before
// assigning either, so a caller that logs the error and carries on never
// holds a half-normalized config (e.g. a canonicalised MusicBrainz URL
// alongside a raw CoverArt one). A future rewrite that can fail must be
// hoisted above the first assignment to preserve this.
//
// MUST only be called on a Config the caller OWNS — one freshly built by
// Load, or a config.Clone of a published snapshot. NEVER call it on a
// RuntimeConfig.Load() result: that pointer is shared with every concurrent
// per-request reader, and mutating it in place is exactly the torn read the
// atomic holder exists to prevent. The copy-on-write sequence is
// clone → mutate → NormalizeAndValidate → Save → hooks → Store.
func (c *Config) Normalize() error {
	return c.normalize(true)
}

// normalize performs Normalize with optional warnings. A settings candidate
// can be checked before a later refusal without logging a value never saved.
func (c *Config) normalize(warn bool) error {
	// Enrich upstream base URLs: trim whitespace + any trailing slash so a
	// self-hosted mirror configured as "https://host/ws/2/" doesn't produce
	// double-slash request paths ("...//release/...").
	//
	// BOTH are computed before EITHER is assigned. This is the only fallible
	// step in Normalize, and it is deliberately first, so a rejected value
	// leaves the receiver completely untouched (see the all-or-nothing note
	// on the doc comment) — a half-normalized config would be the worst
	// outcome for a caller that logs the error and carries on.
	mbBase, err := normalizeBaseURL("enrich.musicbrainzBaseURL", c.Enrich.MusicBrainzBaseURL)
	if err != nil {
		return err
	}
	caaBase, err := normalizeBaseURL("enrich.coverArtBaseURL", c.Enrich.CoverArtBaseURL)
	if err != nil {
		return err
	}
	c.Enrich.MusicBrainzBaseURL = mbBase
	c.Enrich.CoverArtBaseURL = caaBase

	// Everything below is INFALLIBLE. Keep it that way: if a future rewrite
	// here can fail, hoist its computation above the first assignment so the
	// all-or-nothing contract survives.

	// A base URL naming a port and no host (`http://:5000`) is dialled on
	// THIS machine. Warned about, not refused (backlog B36): the value
	// loaded before, and a refusal here would stop the bridge from starting
	// after an update. The harvest pin is checked in its canonical form, so
	// a malformed one (which Validate refuses anyway) is not reported twice,
	// and it carries no userinfo (baseurl.CanonicalHTTPS refuses it). The value
	// is logged as its scheme and host alone (urlOriginForLog): an enrich
	// base may carry a password.
	for _, base := range []struct{ field, value string }{
		{"enrich.musicbrainzBaseURL", mbBase},
		{"enrich.coverArtBaseURL", caaBase},
		{"atlas.harvestBaseUrl", c.Atlas.CanonicalHarvestBaseURL()},
	} {
		if warn && base.value != "" && !baseurl.NamesHost(base.value) {
			validateLogger.Warn(baseURLNamesNoHostWarning, "field", base.field, "value", urlOriginForLog(base.value))
		}
	}

	// autocert.domain: served as the host name it names (AutocertHost), and
	// as InvalidAutocertDomain when it names none, with a warning either
	// way (backlog B66). Public mode publishes `https://<domain>:<port>` to
	// any caller of /v1/health and in every pairing QR, and prints the
	// domain in its banner, so a hand edit that left `user:password@host`
	// here was published whole; every other consumer (the ACME whitelist,
	// the SNI route, the console's Origin allowlist) compares a host and
	// matched nothing. Repaired, never refused: the value loaded before,
	// and Validate refuses only an empty one, which this never leaves.
	//
	// Read in public mode, and by the ACME manager wherever autocert is
	// enabled (Validate checks its prerequisites only in public mode, and
	// serve starts it in either posture and prints the domain). A loopback
	// config with autocert off never reads the field, so its value is left
	// as written and not warned about. A typo'd deployment.mode reports
	// non-public here and Validate surfaces the mode error separately.
	//
	// And a host that is not ASCII is served in its IDNA ASCII form, the form
	// a certificate carries (hostname.Configured, backlog B744): as written,
	// every mint refused it, the ACME manager's included. One with no such
	// form is served as InvalidAutocertDomain, warned about as a value that
	// names no host is. An ASCII host is kept as written.
	if c.IsPublic() || c.Autocert.Enabled {
		d := strings.TrimSpace(c.Autocert.Domain)
		if d != "" {
			host := AutocertHost(d)
			ascii, hasForm := hostname.Configured(host)
			switch {
			case host == "":
				if warn {
					validateLogger.Warn(autocertDomainNamesNoHost, "field", "autocert.domain")
				}
				d = InvalidAutocertDomain
			case !hasForm:
				if warn {
					validateLogger.Warn(autocertDomainHasNoIDNAForm,
						"field", urlFieldForLog("autocert.domain", "https://"+hostForURL(host)))
				}
				d = InvalidAutocertDomain
			default:
				if host != d && warn {
					validateLogger.Warn(autocertDomainServedAsItsHost,
						"field", urlFieldForLog("autocert.domain", "https://"+hostForURL(ascii)))
				}
				if ascii != host && warn {
					validateLogger.Info(autocertDomainServedInIDNAForm,
						"field", urlFieldForLog("autocert.domain", "https://"+hostForURL(ascii)))
				}
				d = ascii
			}
		}
		c.Autocert.Domain = d
	}

	// libraryName: trimmed, and a blank one served as DefaultLibraryName.
	// The name reaches /v1/health (to a caller with no token too), the
	// Bonjour record and the name= of every pairing QR, and the app's
	// pairing parser refuses a code whose name is empty or carries leading
	// or trailing whitespace (TrimLibraryName says which).
	//
	// HERE rather than in applyDefaults, which gave the default only to a
	// name that was exactly "" (so a config written by `bridge init --name
	// "  "` was served as spaces) and which Load runs BEFORE the BRIDGE_*
	// overrides (so a BRIDGE_LIBRARY_NAME of spaces was too). And every
	// writer that is not Load (the console's settings PATCH, init) saves
	// what this leaves, so none can store a name Load would serve
	// differently after a restart. The PATCH refuses a blank name before it
	// gets here: taking it as the default would replace the operator's name
	// with one nobody chose.
	//
	// And repaired (RepairLibraryName), since 2026-09-27: the parser also
	// refuses a name over 256 Characters and one that is not UTF-8, and a
	// config written before the cap, a hand edit, `bridge init --name` from a
	// Latin-1 terminal (saved as `!!binary`) or a BRIDGE_LIBRARY_NAME could
	// hold either. The PATCH and init refuse such a name when it is typed;
	// here, refusing would stop a bridge from starting over a display name,
	// so the name is cut or its bytes replaced, and the log says so, since
	// the operator did not choose the result.
	//
	// And without its control characters, since 2026-11-07 (backlog B744):
	// the runes WithoutControlCharacters removes, which a typed name loses
	// too (CleanTypedLibraryName), so a name served live is the name served
	// after a restart.
	name := RepairLibraryName(c.LibraryName)
	if warn && name != TrimLibraryName(c.LibraryName) {
		validateLogger.Warn("libraryName is longer than a pairing code carries, not UTF-8, or holds control "+
			"characters; serving it repaired",
			"served", name, "runes", utf8.RuneCountInString(c.LibraryName),
			"validUTF8", utf8.ValidString(c.LibraryName),
			"controls", strings.ContainsFunc(c.LibraryName, isControlRune), "max", MaxLibraryNameLength)
	}
	if name == "" {
		name = DefaultLibraryName
	}
	c.LibraryName = name

	// CustomEndpoints: prune-and-warn. Accept HTTPS URLs only. We
	// silently drop malformed / non-HTTPS entries because cert SAN
	// generation downstream treats every kept entry as authoritative — a
	// typo in one entry shouldn't fail the whole `Save` and lock the
	// operator out of the admin console. This never errors; it rewrites
	// the slice with the kept entries only.
	//
	// Per-entry warnings used to be discarded silently (Qodo bot review on
	// PR #92 — without observability, a bad entry just disappeared). We
	// log each at `.warn` so the operator sees the breadcrumb in the
	// bridge logs even though the patch / load doesn't fail.
	//
	// An entry kept without its user name, password, query or fragment
	// (backlog B54) is logged under a message of its own: it was not
	// dropped, and "dropped" would send the operator looking for an
	// endpoint the phone still has.
	kept, warns := ValidateCustomEndpoints(c.CustomEndpoints)
	c.CustomEndpoints = kept
	for _, w := range warns {
		if !warn {
			continue
		}
		if errors.Is(w, errCustomEndpointCredentials) {
			validateLogger.Warn(customEndpointPublishedWithoutCredentials, "err", w)
			continue
		}
		if errors.Is(w, errCustomEndpointIDNAForm) {
			validateLogger.Info(customEndpointPublishedInIDNAForm, "err", w)
			continue
		}
		validateLogger.Warn("dropped invalid custom endpoint", "err", w)
	}
	return nil
}

// NormalizeAndValidate canonicalises c in place and then checks it. This is
// the load-time sequence — `Load` and every caller that persists a mutated
// config (admin settings PATCH, the UPnP-upstream admin writer, `bridge
// init`, `bridge serve`) uses it so the saved YAML carries the canonical
// form. Same ownership rule as Normalize: the receiver must be a config the
// caller owns, never a published RuntimeConfig snapshot.
func (c *Config) NormalizeAndValidate() error {
	if err := c.Normalize(); err != nil {
		return err
	}
	return c.Validate()
}

// NormalizeAndValidateQuiet applies the same checks without warning or
// changing the process-wide player-off reason. Call it on a private clone
// when a later condition may refuse the candidate before it is saved.
func (c *Config) NormalizeAndValidateQuiet() error {
	if err := c.normalize(false); err != nil {
		return err
	}
	return c.validate(false)
}

// Validate checks invariants the server relies on. Called automatically by
// Load (via NormalizeAndValidate); exposed for tests and for callers that
// construct Config in memory.
//
// Validate is a PURE PREDICATE and MUST stay one — it reads the receiver and
// returns a verdict, never writing a field. Canonicalisation lives in
// Normalize. This matters because `RuntimeConfig` publishes an immutable
// snapshot that every request reads concurrently: the natural-looking
// `rc.Load().Validate()` would, if Validate mutated, write straight into the
// live snapshot and race every reader. Keeping the write side in a
// separately-named method makes that mistake impossible to make by accident.
// The one thing it keeps is the process's, never the receiver's: the reason
// it last logged output.player off for, so that line is written once each
// time the reason changes, not at every Load and settings save
// (logPlayerOff). And where a start of bridge serve gave the config its
// scope, it notes there the legacy DSD keys it warned of, the start's and not
// the receiver's either (LegacyDSDWarnings).
func (c *Config) Validate() error {
	return c.validate(true)
}

func (c *Config) validate(warn bool) error {
	// Surface deployment.mode typos at load time rather than letting
	// them silently fall through to "loopback" (IsPublic-returns-false
	// on unknown values would mask public-mode intent).
	if _, err := c.Deployment.EffectiveMode(); err != nil {
		return err
	}
	if err := c.Output.Problem(); err != nil {
		return err
	}
	// output.player is never a reason to refuse the config: a block that
	// does not read or is refused turns the player off, and MPD, the
	// library and the server load as they would without it. The reason is
	// logged once each time it changes, and names no serial. Nothing here
	// reads hardware, sysfs or the interfaces: whether a LAN is up yet is the
	// player's runtime state.
	if warn {
		_, why := c.PlayerEnabled(c.playerPlatform())
		logPlayerOff(why)
		// The legacy DSD keys still load and are never a refusal (B728); a
		// start's scope says each once, whichever reader validates.
		c.legacyDSD.Warn(c.Output.Player)
	}

	// Retention: a NON-ZERO playback-history window below the longest
	// bounded smart-mix window is REFUSED, not clamped. 30 days would
	// silently gut the time-of-day and session families, and a value that
	// quietly does something other than what it says is worse than an
	// error at load. Zero (keep forever) is always fine and is the
	// default; negative is nonsense.
	if d := c.Retention.PlaybackHistoryDays; d != 0 {
		if d < 0 {
			return errors.New("retention.playbackHistoryDays: must not be negative (0 = keep forever)")
		}
		if d < MinPlaybackHistoryRetentionDays {
			return fmt.Errorf(
				"retention.playbackHistoryDays: that value is below the %d-day floor — the smart-mix "+
					"families read windows up to %d days, so a shorter retention would silently "+
					"empty them. Use 0 to keep everything, or a value >= %d",
				MinPlaybackHistoryRetentionDays, MinPlaybackHistoryRetentionDays,
				MinPlaybackHistoryRetentionDays)
		}
		if d > MaxRetentionDays {
			return fmt.Errorf(
				"retention.playbackHistoryDays: that value is above the %d-day ceiling — past roughly "+
					"349 years the cutoff timestamp overflows and the reap deletes the ENTIRE "+
					"table rather than nothing. Use 0 to keep everything",
				MaxRetentionDays)
		}
	}
	// The same ceiling, for the same overflow. This half is the more
	// dangerous one: ErrNoLiveTokens guards only the ORPHAN reap, so a
	// wrapped cutoff here empties device_registrations including rows
	// bound to live, working tokens.
	if d := c.Retention.DeviceRegistrationDays; d != 0 {
		if d < 0 {
			return errors.New("retention.deviceRegistrationDays: must not be negative (0 = keep forever)")
		}
		if d > MaxRetentionDays {
			return fmt.Errorf(
				"retention.deviceRegistrationDays: that value is above the %d-day ceiling — past roughly "+
					"349 years the cutoff timestamp overflows and the reap deletes EVERY "+
					"registration, including ones bound to live tokens. Use 0 to keep them",
				MaxRetentionDays)
		}
	}

	// LibraryRoots: loopback installs require at least one root at
	// load time. Public installs may legitimately boot with no roots
	// (operator hasn't mounted the FUSE drive yet, will add via
	// `bridge library add` after the bridge is up) — log a warn so
	// the breadcrumb is visible without failing startup.
	// An output-only bridge (output.mpd: on) reports the player and the
	// DAC and serves no tracks, so it has no library root. auto stays a
	// library install: Validate does not dial MPD to decide.
	if len(c.LibraryRoots) == 0 && c.Output.Mode() != "on" {
		if !c.IsPublic() {
			return errors.New("libraryRoots: must have at least one entry")
		}
		if warn {
			validateLogger.Warn("no library roots configured — add via admin or `bridge library add`")
		}
	}
	for _, r := range c.LibraryRoots {
		if r == "" {
			return errors.New("libraryRoots: entries must not be empty")
		}
	}
	// NOTE: existence + is-directory checks for LibraryRoots have
	// deliberately been pulled OUT of Validate() and into
	// CheckLibraryRootsAccessible. Rationale (see CLAUDE.md "Things
	// that have bitten before"): public-mode VPS deployments run the
	// daemon as a non-root user against a FUSE-mounted library that
	// only the daemon user can stat. `sudo bridge update` / `sudo
	// bridge status` then run as root and the stat returns EACCES,
	// taking down the entire CLI path including update + status
	// regardless of whether those subcommands actually need the
	// library. Validate() is now a pure shape check; runtime
	// accessibility is the caller's decision — `bridge serve`
	// invokes CheckLibraryRootsAccessible at startup with
	// mode-dependent strictness, mutation paths (`bridge library
	// add`, admin's apiRootsAdd) already stat independently.
	if c.ScanIntervalSec < 1 || c.ScanIntervalSec > maxIntervalSeconds {
		return fmt.Errorf("scanIntervalSec: must be between 1 and %d", maxIntervalSeconds)
	}
	// upload.sessionTtlSeconds feeds a time.Duration(n) * time.Second
	// conversion that overflows to a NEGATIVE duration past ~9.2e9, and
	// time.NewTicker panics on a non-positive interval — so an unchecked
	// value here is a startup crash, not a slow sweeper.
	if c.Upload.SessionTTLSeconds < 0 || c.Upload.SessionTTLSeconds > maxIntervalSeconds {
		return fmt.Errorf("upload.sessionTtlSeconds: must be between 0 and %d (0 uses the default)",
			maxIntervalSeconds)
	}
	if c.Library.TrashTtlSeconds < 0 || c.Library.TrashTtlSeconds > maxIntervalSeconds {
		return fmt.Errorf("library.trashTtlSeconds: must be between 0 and %d (0 uses the default)",
			maxIntervalSeconds)
	}
	// Enrich upstream base URLs: require an absolute http(s) URL —
	// surfaces typos at load time instead of as silent runtime enrichment
	// failures. The normalized value is DISCARDED here; rewriting the
	// field is Normalize's job (Validate stays a pure predicate).
	if _, err := normalizeBaseURL("enrich.musicbrainzBaseURL", c.Enrich.MusicBrainzBaseURL); err != nil {
		return err
	}
	if _, err := normalizeBaseURL("enrich.coverArtBaseURL", c.Enrich.CoverArtBaseURL); err != nil {
		return err
	}
	// Enrich cover size: 0 is the "default (1200)" sentinel; otherwise it
	// must be one of CAA's native tiers or every cover fetch 404s.
	switch c.Enrich.CoverSize {
	case 0, 250, 500, 1200:
	default:
		return errors.New("enrich.coverSize: must be one of 250, 500, 1200 (or 0 for the default 1200)")
	}
	// Artwork cache cap: a negative value is almost certainly a typo. Zero
	// is the valid "unbounded" sentinel; positive is a byte cap. Surface a
	// negative at load time rather than letting the sweeper silently treat
	// it as unbounded.
	if c.Artwork.CacheMaxBytes < 0 {
		return errors.New("artwork.cacheMaxBytes: must be >= 0 (0 = unbounded)")
	}
	// atlas.metaTtlHours: a huge value overflows the `time.Duration(h) *
	// time.Hour` multiply in EffectiveMetaTTL — int64 wraps to a NEGATIVE
	// TTL, which inverts every freshness comparison. Zero / negative are
	// the documented "use the 30-day default" sentinel, so only the top
	// end needs a bound (one year, expressed in hours).
	if c.Atlas.MetaTTLHours > maxIntervalHours {
		return fmt.Errorf("atlas.metaTtlHours: must be <= %d (one year); 0 uses the default", maxIntervalHours)
	}
	// atlas.harvestBaseUrl pins which Atlas host the credential endpoint will
	// accept, so a malformed value must fail at load rather than silently
	// reduce to "" and leave the endpoint unpinned — the failure mode this
	// field exists to prevent. Same shape the handler enforces on the wire.
	// Named by its scheme and host alone (urlFieldForLog), since what it is
	// refused for can be a password, a token or a query (backlog B54), so
	// the message says every part a plain base URL leaves out.
	if strings.TrimSpace(c.Atlas.HarvestBaseURL) != "" && c.Atlas.CanonicalHarvestBaseURL() == "" {
		return fmt.Errorf("%s: must be a plain https base URL (https://host[:port]), "+
			"with no user name, password, path, query or fragment",
			urlFieldForLog("atlas.harvestBaseUrl", c.Atlas.HarvestBaseURL))
	}
	// dlna.listenAddress: the DLNA HTTP server binds this value
	// directly, so a bogus host:port (unparseable, or an
	// out-of-range / non-numeric port) must surface at load time
	// rather than as an opaque listener error deep in startup.
	// Only checked when the feature is on; EffectiveDLNAListenAddress
	// substitutes the default for an empty value, so this validates
	// what is actually bound.
	if c.DLNA.Enabled {
		if err := ValidateBindAddress("dlna.listenAddress", c.DLNA.EffectiveDLNAListenAddress()); err != nil {
			return err
		}
	}
	// DLNA discovery: TTL must be strictly greater than the
	// M-SEARCH interval — otherwise we'd evict still-online
	// renderers between cycles (the M-SEARCH cycle is the only
	// observation source per the discovery client's
	// no-NOTIFY-listener design). Per CodeRabbit MAJOR round-1
	// on PR #305 — the prior shape documented the invariant in
	// the field docblock but didn't enforce it.
	if c.DLNA.Discovery.Enabled {
		// Standardized negative-interval handling (r1 review): reject a
		// negative cadence/TTL loudly rather than letting EffectiveX's
		// `> 0` guards silently substitute the default. Co-located with
		// the existing TTL-vs-interval check + gated on Enabled, matching
		// the upnpUpstream block's pattern.
		if c.DLNA.Discovery.MSearchIntervalSeconds < 0 || c.DLNA.Discovery.MSearchIntervalSeconds > maxIntervalSeconds {
			return fmt.Errorf("dlna.discovery.msearchIntervalSeconds: must be between 0 and %d (0 uses the default)", maxIntervalSeconds)
		}
		if c.DLNA.Discovery.RendererTTLSeconds < 0 || c.DLNA.Discovery.RendererTTLSeconds > maxIntervalSeconds {
			return fmt.Errorf("dlna.discovery.rendererTTLSeconds: must be between 0 and %d (0 uses the default)", maxIntervalSeconds)
		}
		ms := c.DLNA.Discovery.EffectiveMSearchInterval()
		ttl := c.DLNA.Discovery.EffectiveRendererTTL()
		if ttl <= ms {
			return fmt.Errorf(
				"dlna.discovery: rendererTTLSeconds must be > msearchIntervalSeconds, each as it takes effect (0 is the default, %v and %v) — otherwise still-online renderers evict between cycles",
				DefaultDLNADiscoveryRendererTTL, DefaultDLNADiscoveryMSearchInterval,
			)
		}
	}
	if err := c.UPnPUpstream.Validate(); err != nil {
		return err
	}
	// A negative regeneration cadence is always a typo — reject it loudly
	// instead of letting EffectiveRegenerateInterval's `> 0` guard silently
	// substitute the 24h default (same standardized handling as the
	// upnpUpstream cadences above).
	if c.SmartPlaylists.RegenerateIntervalSec < 0 || c.SmartPlaylists.RegenerateIntervalSec > maxIntervalSeconds {
		return fmt.Errorf("smartPlaylists.regenerateIntervalSec: must be between 0 and %d (0 uses the default 24h)", maxIntervalSeconds)
	}
	// Public-mode refusal for upnpUpstream. The feature relies on SSDP
	// multicast (LAN-only by spec) AND a route to the upstream's
	// RFC1918 byte URLs (e.g. http://192.168.0.62:8200/MediaItems/...
	// — unreachable from a public VPS). Enabling it on a public bridge
	// would burn CPU on a multicast loop that hears nothing AND fail
	// every proxy fetch. Refuse loudly at load time, matching the
	// mdns.enabled / DLNA.Enabled patterns above.
	if c.IsPublic() && c.UPnPUpstream.Enabled {
		return errors.New("upnpUpstream.enabled: must be false in public mode (SSDP multicast is LAN-only AND the upstream's RFC1918 byte URLs are unreachable from a public VPS)")
	}
	if (c.TLSCertPath == "") != (c.TLSKeyPath == "") {
		return errors.New("tlsCertPath and tlsKeyPath: must be set together, or both empty")
	}
	if err := ValidateBindAddress("listenAddress", c.ListenAddress); err != nil {
		return err
	}
	// AdminAddress: loopback installs enforce the historical loopback
	// trust boundary (admin console has no auth in loopback mode, so
	// loopback binding IS the security boundary; the one socket beyond
	// it is AdminLANAddress's, the operator's explicit opt-in, checked
	// below, backlog B989). Public installs
	// require a parseable host:port but allow non-loopback binds —
	// the admin auth layer (gated on IsPublic) becomes the trust
	// boundary instead. See internal/adminauth and the
	// `deployment.adminTLSTerminatedByProxy` knob for the
	// reverse-proxy posture.
	if c.IsPublic() {
		if c.AdminAddress == "" {
			return errors.New("adminAddress: must not be empty in public mode")
		}
		if err := ValidateBindAddress("adminAddress", c.AdminAddress); err != nil {
			return err
		}
		// Trim before the empty check so a whitespace-only
		// value ("   ") fails fast with the same error message
		// (CodeRabbit Minor review post-PR-#292). Persisting the
		// trimmed form back into the config — so downstream
		// consumers (tlsacme.New, the admin Origin allowlist,
		// the SNI gate) all see the canonical value — is
		// Normalize's job; Validate only checks.
		if strings.TrimSpace(c.Autocert.Domain) == "" {
			return errors.New("autocert.domain: must be set in public mode (the publicly-routable hostname iOS clients dial)")
		}
		// Admin-TLS gate: either the bridge terminates TLS itself
		// (autocert.enabled, using the same cert via the SNI
		// switcher), or an external reverse proxy terminates TLS
		// and forwards plain HTTP to the bridge's admin listener.
		// Serving the admin console over plain HTTP without a
		// proxy in front would leak session cookies + credentials
		// over the open internet — and `Secure` cookies (mandatory
		// in public mode) would refuse to be sent over HTTP
		// anyway, surfacing as a silent login failure.
		if !c.Deployment.AdminTLSTerminatedByProxy && !c.Autocert.Enabled {
			return errors.New("public mode requires either deployment.adminTLSTerminatedByProxy: true OR autocert.enabled: true — admin console cannot be served over plain HTTP")
		}
		// mDNS in public mode is a misconfiguration: a VPS has no
		// LAN to advertise on (interfaces are routable WAN
		// addresses), and the Bonjour TXT records leak the
		// bridge's protocol version + library name to anyone
		// scanning the local subnet at the VPS provider. The
		// EffectiveMDNSEnabled default for public mode is false,
		// so an operator who hasn't touched the field is fine;
		// only an EXPLICIT `mdns.enabled: true` reaches here.
		if c.MDNS.Enabled != nil && *c.MDNS.Enabled {
			return errors.New("mdns.enabled: must be false in public mode (no LAN to advertise on; TXT records leak library metadata)")
		}
		// ACME / autocert prerequisites.
		if c.Autocert.Enabled {
			if c.Autocert.Email == "" {
				return errors.New("autocert.email: must be set when autocert.enabled (LE registers the account key against this address)")
			}
			// TLS-ALPN-01 is validated by LE only on TCP/443.
			// The operator must either bind :443 directly OR
			// confirm an external port-forward maps WAN:443 →
			// the bridge's listenAddress.
			if !listenAddrIsPort443(c.ListenAddress) && !c.Autocert.External443Mapping {
				return errors.New("autocert.enabled requires listenAddress on port :443 OR autocert.external443Mapping: true — listenAddress names another port (LE's TLS-ALPN-01 challenge is only validated on TCP/443)")
			}
		}
	} else if err := ValidateLoopbackAddress("adminAddress", c.AdminAddress); err != nil {
		return err
	}
	// AdminLANAddress (backlog B989): a shape check of the console's
	// home-network address, never a question about the host, which serve's
	// bind asks.
	if err := c.validateConsoleLAN(); err != nil {
		return err
	}
	// Demo-mode static token: must be a well-formed SHA-256 hex digest
	// when set. Checked regardless of demo.enabled so a typo'd hash is
	// caught the moment it lands in the file, not months later when the
	// operator flips enabled and every baked-in client 401s.
	if c.Demo.TokenSHA256 != "" && !isSHA256Hex(c.Demo.TokenSHA256) {
		return errors.New("demo.tokenSHA256: must be 64 hex characters (the SHA-256 of the raw bearer token)")
	}
	if c.Update.QuietHours != "" {
		if _, _, err := ParseQuietHours(c.Update.QuietHours); err != nil {
			return fmt.Errorf("update.quietHours: %w", err)
		}
	}
	if err := validateVariantsDir(c.Upscale.VariantsDir, c.LibraryRoots); err != nil {
		return fmt.Errorf("upscale.variantsDir: %w", err)
	}
	if err := validateRenderTempDir(c.Upscale.TempDir, c.LibraryRoots); err != nil {
		return fmt.Errorf("upscale.tempDir: %w", err)
	}
	// upscale / analysis worker + queue counts: zero is the documented
	// "use the computed default" sentinel (EffectiveWorkers /
	// EffectiveQueueCap substitute it), so a negative is always a typo.
	// Reject it loudly rather than let the `> 0` guards silently swallow
	// it — matching the negative-cadence handling elsewhere in Validate.
	if c.Upscale.Workers < 0 {
		return errors.New("upscale.workers: must be >= 0 (0 uses the computed default)")
	}
	if c.Upscale.QueueCap < 0 {
		return errors.New("upscale.queueCap: must be >= 0 (0 uses the default)")
	}
	// Auto-optimize cadence: ceiling-checked per the #529 overflow
	// invariant — `time.Duration(n) * time.Second` wraps NEGATIVE past
	// ~9.2e9 and `time.NewTicker` panics on a non-positive interval, so
	// an absurd YAML value would crash `bridge serve` at startup rather
	// than misbehave. Negatives are legal here (AutoOptimizeInterval
	// clamps them to the inherited scan cadence) so only the ceiling
	// needs refusing.
	if c.Upscale.AutoOptimize.IntervalSec > maxIntervalSeconds {
		return fmt.Errorf("upscale.autoOptimize.intervalSec: must be <= %d (0 inherits scanIntervalSec)",
			maxIntervalSeconds)
	}
	if c.Analysis.Workers < 0 {
		return errors.New("analysis.workers: must be >= 0 (0 uses the computed default)")
	}
	if c.Analysis.QueueCap < 0 {
		return errors.New("analysis.queueCap: must be >= 0 (0 uses the default)")
	}
	// Fingerprint: shape checks only. Deliberately NOT "enabled requires a
	// key" — a host with BRIDGE_FINGERPRINT_ENABLED set and no key must still
	// BOOT, degrading the feature to off with a stderr line, exactly as a
	// missing sox does for upscaling. Refusing to start would turn a missing
	// optional credential into an outage.
	if c.Fingerprint.Workers < 0 {
		return errors.New("fingerprint.workers: must be >= 0 (0 uses the default)")
	}
	if c.Fingerprint.MaxPerRun < 0 {
		return errors.New("fingerprint.maxPerRun: must be >= 0 (0 uses the default)")
	}
	if c.Fingerprint.LengthSeconds < 0 {
		return errors.New("fingerprint.lengthSeconds: must be >= 0 (0 uses the default)")
	}
	if c.Fingerprint.SweepIntervalHours < 0 || c.Fingerprint.SweepIntervalHours > maxIntervalHours {
		return fmt.Errorf("fingerprint.sweepIntervalHours: must be between 0 and %d", maxIntervalHours)
	}
	// Duplicates: the resolver IS the validation (unknown value → error),
	// so a typo'd policy fails at load rather than silently serving with
	// the default.
	if _, err := c.Duplicates.EffectiveFilter(); err != nil {
		return err
	}
	if c.Update.CheckIntervalHours < 0 || c.Update.CheckIntervalHours > maxIntervalHours {
		return fmt.Errorf("update.checkIntervalHours: must be between 0 and %d", maxIntervalHours)
	}
	if c.Backup.IntervalHours != nil && (*c.Backup.IntervalHours < 0 || *c.Backup.IntervalHours > maxIntervalHours) {
		return fmt.Errorf("backup.intervalHours: must be between 0 and %d (0 disables, omit for default)", maxIntervalHours)
	}
	// Standardize negative-interval handling: reject loudly rather than
	// silently clamp-to-disabled (the EffectiveX helpers still clamp as
	// defense-in-depth, but a negative is always a misconfiguration the
	// operator should hear about — matching CheckIntervalHours /
	// IntervalHours above). 0 = "disabled", nil/omitted = "use default".
	if c.Integrity.VariantSweepIntervalSec != nil && (*c.Integrity.VariantSweepIntervalSec < 0 || *c.Integrity.VariantSweepIntervalSec > maxIntervalSeconds) {
		return fmt.Errorf("integrity.variantSweepIntervalSec: must be between 0 and %d (0 disables, omit for default)", maxIntervalSeconds)
	}
	if c.Integrity.OrphanSidecarSweepIntervalSec != nil && (*c.Integrity.OrphanSidecarSweepIntervalSec < 0 || *c.Integrity.OrphanSidecarSweepIntervalSec > maxIntervalSeconds) {
		return fmt.Errorf("integrity.orphanSidecarSweepIntervalSec: must be between 0 and %d (0 disables, omit for default)", maxIntervalSeconds)
	}
	// A percentage: refuse (never clamp) anything outside 0..100, like
	// every other bounded knob here — a typo'd 200 would silently mean
	// "disabled", which is the setting an operator least expects to reach
	// by accident.
	if c.Integrity.VariantSweepMaxDeletePercent != nil && (*c.Integrity.VariantSweepMaxDeletePercent < 0 || *c.Integrity.VariantSweepMaxDeletePercent > 100) {
		return fmt.Errorf("integrity.variantSweepMaxDeletePercent: must be between 0 and 100 (100 disables the guard, omit for default %d)", DefaultVariantSweepMaxDeletePercent)
	}
	// backup.Keep: a negative value deletes no snapshot by count (a prune
	// that runs still sweeps orphaned folders), and 0 is the
	// default (EffectiveKeep). No upper-bound check — an operator who
	// wants 1000 retained snapshots is making a disk-space choice we
	// don't second-guess.

	// CustomEndpoints is deliberately NOT checked here. It is
	// prune-and-warn, never fatal (ValidateCustomEndpoints returns
	// `(kept, warnings)` — no error), so there is no verdict for a pure
	// predicate to render. The prune + the per-entry `.warn` logging live
	// in Normalize, which owns every rewrite.

	// tailscale.mode: surface typos at config-load time rather than
	// deep inside the lifecycle wiring. Without this gate a typo'd
	// `mode: tnset` would silently fall through to `bridge serve`'s
	// EffectiveMode call which prints the error and exits 2 — already
	// safe, but the operator gets the error from the same surface as
	// every other field's validation here. Gemini medium on PR #249.
	if _, err := c.Tailscale.EffectiveMode(); err != nil {
		return err
	}
	return nil
}

// validateVariantsDir checks the `upscale.variantsDir` setting
// against two constraints that, if violated, would catastrophically
// tangle variants with source files OR produce a path the transcode
// pool can't write to:
//
//  1. MUST be absolute. A relative path would be resolved against
//     the bridge process's working directory — which differs between
//     `bridge serve` (typically the launchd / systemd cwd) and
//     `bridge upscale` (operator-launched, varies). Variants written
//     in one context would be unfindable in the other.
//  2. MUST NOT resolve under any library root. The library is
//     read-only by design (CLAUDE.md PR #75 invariant); writing
//     variants into it would break the contract AND surface to
//     scanner re-scans as mystery audio files. The check uses
//     `filepath.Rel` to handle symlink-cleanup edge cases.
//
// Empty `variantsDir` is the documented "use the default
// <dataDir>/transcoded" path — always valid; nothing to check.
// Directory existence is NOT validated here; `os.MkdirAll` on first
// upscale creates it as needed.
//
// Pure / no I/O beyond the optional Stat for the conflict check.
func validateVariantsDir(variantsDir string, libraryRoots []string) error {
	if variantsDir == "" {
		return nil
	}
	if !filepath.IsAbs(variantsDir) {
		return errors.New("must be an absolute path")
	}
	// Containment check with link resolution on both sides (CodeRabbit
	// Major on PR D1): a lexical-only check could be bypassed by a symlink in
	// either the variantsDir OR a library root that resolves into the other
	// tree, and on Windows by a junction, which fsutil resolves too since
	// filepath.EvalSymlinks stopped following one (Go 1.23). fsutil.IsUnderAny is the single canonical form, shared with
	// CheckAddedRoot, the admin handler + the `bridge variants move` CLI so
	// all of them stay in lockstep.
	if matched := rootContainment(variantsDir, libraryRoots); matched != "" {
		return fmt.Errorf("must not be under a library root, %s (variants would tangle with source files)", libraryRootIndex(matched, libraryRoots))
	}
	return nil
}

// rootContainment is how Validate and CheckAddedRoot ask whether a directory
// setting resolves under a library root: fsutil.IsUnderAny, which resolves
// each root, so a load of a config that sets upscale.variantsDir or
// upscale.tempDir waits on every root, one whose mount does not answer
// included (bridge doctor bounds its load for that, backlog B650).
// SetRootContainmentForTest replaces it.
var rootContainment = fsutil.IsUnderAny

// SetRootContainmentForTest makes Validate's checks of upscale.variantsDir
// and upscale.tempDir against the library roots, and CheckAddedRoot's against
// a folder being added, ask fn in place of fsutil.IsUnderAny, and returns what
// puts it back: a test stands in for a root whose resolution does not answer,
// which no filesystem a test can make provides. Tests only, and
// process-global: a test that sets it does not call t.Parallel, and puts it
// back once every load it started has returned.
func SetRootContainmentForTest(fn func(candidate string, roots []string) string) (restore func()) {
	prev := rootContainment
	rootContainment = fn
	return func() { rootContainment = prev }
}

// libraryRootIndex names the library root matched, one of roots, by its
// place in libraryRoots, never its path: a refusal of a directory setting
// carries no value, its own or another setting's.
func libraryRootIndex(matched string, roots []string) string {
	if i := slices.Index(roots, matched); i >= 0 {
		return fmt.Sprintf("libraryRoots[%d]", i)
	}
	return "libraryRoots"
}

// CheckAddedRoot refuses a folder about to join the library where
// upscale.variantsDir or upscale.tempDir, when set, is that folder or lies in
// it (backlog B1865). Validate refuses such a config, but a load finds it too
// late: the bridge does not start on it, and a library that went from one
// folder to two has dropped its index and unlinked its converted copies by
// then. Both ways of adding a folder ask this before they change anything,
// and show its words as they are: they name the setting and no path.
//
// It asks for each folder as c holds it and as a BRIDGE_* variable of this
// process sets it at a start of the config at path, the variables taken as
// loadsAtNextStart takes them: without a word, and a relative one resolved
// against that file's folder. The two differ once the console has changed a
// setting a variable gave: the running bridge uses the change, and the next
// start the variable. One folder named twice is looked up once.
//
// The checks of those two settings are the only ones of Validate that one
// more folder can break, so no candidate config is loaded to find out. An
// empty setting refuses nothing: its default lies in the data directory,
// which the scan leaves out, or in the system's temp folder.
func (c *Config) CheckAddedRoot(path, root string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("abs config path: %w", err)
	}
	var start Config
	start.applyEnvOverridesAs(false)
	start.resolvePaths(filepath.Dir(abs))
	for _, out := range []struct{ folder, setting, now, atStart string }{
		{"the folder for converted files", "upscale.variantsDir", c.Upscale.VariantsDir, start.Upscale.VariantsDir},
		{"the folder the bridge renders in", "upscale.tempDir", c.Upscale.TempDir, start.Upscale.TempDir},
	} {
		for _, dir := range slices.Compact([]string{out.now, out.atStart}) {
			if dir != "" && rootContainment(dir, []string{root}) != "" {
				return fmt.Errorf("this folder is, or holds, %s (%s), and the bridge would not start with it in the library: "+
					"choose another folder, or first set %[2]s to a folder outside this one, wherever it is set. A running bridge "+
					"takes a change made in bridge.yaml or in a BRIDGE_* variable only when it restarts", out.folder, out.setting)
			}
		}
	}
	return nil
}

// validateRenderTempDir checks `upscale.tempDir` against the same two
// constraints as validateVariantsDir, for the same reasons: a relative
// path resolves differently under `bridge serve` and the CLI, and a
// scratch directory under a library root would surface multi-GB `.sox`
// intermediates to the scanner's walk (they carry no audio extension, so
// they would not index — but the read-only-library invariant holds for
// every write, not only the ones that happen to be harmless). Empty is
// the documented "OS temp dir" default and needs no check; existence is
// not validated (the render creates the subdirectory).
func validateRenderTempDir(tempDir string, libraryRoots []string) error {
	if tempDir == "" {
		return nil
	}
	if !filepath.IsAbs(tempDir) {
		return errors.New("must be an absolute path")
	}
	if matched := rootContainment(tempDir, libraryRoots); matched != "" {
		return fmt.Errorf("must not be under a library root, %s (render scratch would land inside the read-only library)", libraryRootIndex(matched, libraryRoots))
	}
	return nil
}

// CheckUploadStagingDir refuses an upload.stagingDir the bridge could not use,
// naming the setting and the reason but no path. It writes nothing: serve asks
// it before it makes the folder (upload.PrepareStaging), and so does
// `serve --validate-config`. A folder that is not there passes where the one
// above it is, because a start makes its last part, and only that: a disk that
// is not mounted is then no folder to make.
func (c *Config) CheckUploadStagingDir() error {
	dir := c.Upload.StagingDir
	if dir == "" {
		return nil
	}
	info, err := os.Stat(dir)
	if _, lerr := os.Lstat(dir); os.IsNotExist(lerr) {
		info, err = os.Stat(filepath.Dir(dir))
	}
	switch at := fsutil.EvalSymlinksOrClean(dir); {
	case err != nil:
		return fmt.Errorf("upload.stagingDir: the folder, or the one above it, is not there or cannot be read (%s)", fsutil.ErrorWithoutPath(err))
	case !info.IsDir():
		return errors.New("upload.stagingDir: it, or what is above it, is a file and not a folder")
	case filepath.Dir(at) == at:
		return errors.New("upload.stagingDir: it must not be the top of a filesystem")
	}
	return c.CheckUploadStagingOverlap()
}

// CheckUploadStagingOverlap refuses an upload.stagingDir that is, holds or
// lies inside a library root or a folder the bridge keeps its own files in,
// links resolved on both sides (fsutil.IsUnderAny, which compares a root whose
// volume is away by its written path). Serve asks it of the config it starts
// with, and the console and the command line before they add a library root or
// move the renditions folder: chosen is a folder the config does not name yet.
func (c *Config) CheckUploadStagingOverlap(chosen ...string) error {
	at := c.Upload.StagingDir
	names := append(slices.Repeat([]string{"the folder chosen"}, len(chosen)),
		"dataDir", "upscale.variantsDir", "upscale.tempDir", "autocert.cacheDir", "a library folder")
	dirs := slices.Concat(chosen, []string{c.DataDir, c.Upscale.VariantsDir, c.Upscale.TempDir, c.Autocert.CacheDir}, c.LibraryRoots)
	for i, dir := range dirs {
		if at != "" && dir != "" && (fsutil.IsUnderAny(at, []string{dir}) != "" || fsutil.IsUnderAny(dir, []string{at}) != "") {
			return fmt.Errorf("upload.stagingDir and %s must be two separate folders, neither inside the other", names[min(i, len(names)-1)])
		}
	}
	return nil
}

// CheckFiledStagingOverlap is CheckUploadStagingOverlap of chosen and the
// upload.stagingDir the config file itself names, whatever a variable of this
// process says: that is the folder the file still names once a writer outside
// the live holder has saved it (KeepFiledSwitches).
func (c *Config) CheckFiledStagingOverlap(chosen string) error {
	return (&Config{Upload: UploadConfig{StagingDir: c.filedStagingAt}}).CheckUploadStagingOverlap(chosen)
}

// CheckUploadReceiverProof refuses an upload.receiverProofFile the bridge could
// not use as it stands, naming the settings and no path (backlog B2023): a
// relative one, one whose folder, its links resolved, lies in the library, where
// whoever may write music could write the proof of it, and one without an
// upload.stagingDir, since a mount that answers every sync with success keeps no
// record of what is on its way. It opens nothing: the document comes and goes
// with the program that writes it. Serve and its settings check ask it of the
// config they start with, and whatever adds a library root before it changes
// anything: chosen is a folder the config does not name yet. Without a receiver,
// and on a demo, which never receives, the setting has no effect, and nothing is
// refused.
func (c *Config) CheckUploadReceiverProof(chosen ...string) error {
	file := c.Upload.ReceiverProofFile
	switch {
	case file == "" || !c.Upload.Receiver || c.Demo.Enabled:
		return nil
	case !filepath.IsAbs(file):
		return errors.New("upload.receiverProofFile: it must be an absolute path")
	case fsutil.IsUnderAny(filepath.Dir(file), slices.Concat(chosen, c.LibraryRoots)) != "":
		return errors.New("upload.receiverProofFile: it must not lie in a library folder")
	case c.Upload.StagingDir == "":
		return errors.New("upload.receiverProofFile needs upload.stagingDir too, a folder on a disk of this machine's own: set both, or neither")
	}
	return nil
}

// CheckFiledReceiverProof refuses a folder about to join the library that holds
// the upload.receiverProofFile the config file at path names now, whatever a
// variable of this process says: a save leaves that one in the file
// (filedEnvValues, KeepFiledSwitches), and a start without the variable would not
// come up on it. Such a start can lose the other variables too, so it is asked
// where this process or the file receives music, and spared where both are a
// demo's. A file that cannot be read or decoded refuses nothing here: the save
// refuses it itself.
func (c *Config) CheckFiledReceiverProof(path, chosen string) error {
	var own Config
	raw, err := readConfigFile(path)
	if err != nil || DecodeFile(raw, &own) != nil {
		return nil
	}
	file := own.Upload.ReceiverProofFile
	receives := (own.Upload.Receiver || c.Upload.Receiver) && !(own.Demo.Enabled && c.Demo.Enabled)
	if receives && filepath.IsAbs(file) && fsutil.IsUnderAny(filepath.Dir(file), []string{chosen}) != "" {
		return errors.New("upload.receiverProofFile as the config file has it: it must not lie in a library folder")
	}
	return nil
}

// maxCustomEndpointHostLen caps the per-entry hostname at the RFC 1035
// maximum FQDN length. Each accepted hostname is added to the
// generated TLS certificate's SAN list (via internal/advertise's
// CertSANConfig); without a cap, a typo'd or hostile entry could bloat
// the cert binary unboundedly. IPv6 string-form fits comfortably below
// this ceiling (max ~45 chars), so a single bound covers both forms.
//
// Unexported because it's an implementation detail of
// ValidateCustomEndpoints — only this file and its same-package tests
// should reference it.
const maxCustomEndpointHostLen = 255

// errCustomEndpointCredentials is what a custom endpoint carrying a user
// name, a password, a path, a query or a fragment is refused, or published
// without them, for: the parts of a URL that can carry a credential.
// /v1/health publishes the list to any caller, a token or none, and every
// pairing QR carries it (backlog B54). The bridge's own listener reads none
// of them, and the phone relies on none: it sets its own Authorization
// header (the bearer token) on every request, its request delegates cancel
// every challenge but the server's certificate, and its request builder
// sets the query of every request that has one, the file routes included
// (BridgeSourceClient's PinningDelegate, PinningTaskDelegate and
// buildRequest, read 2026-09-28).
//
// The path since backlog B66. buildRequest sets every data request's path
// over the endpoint's, and the requests that append to it instead (the
// pairing requests and the redeem, the first-contact /v1/health probe and
// the /v1/events stream, through appendingPathComponent) reach a path the
// bridge does not serve, which answers 404: a redeem that meets one fails
// pairing ("doesn't accept pairing codes"). So no deployment used a path,
// every request reaches the bridge without it, and a token someone put in
// one reached every caller of /v1/health for nothing (read in the app's
// BridgeSourceClient, BridgePairingClient, BridgeEventStream and
// BridgePairingPersistence, 2026-09-30). A bare "/" is not counted: it is
// the root, and the ordinary way to paste an endpoint.
var errCustomEndpointCredentials = errors.New("carries a user name, password, path, query or fragment, " +
	"which /v1/health (answering any caller) and every pairing QR would publish")

// customEndpointPublishedWithoutCredentials is what Normalize logs, once per
// entry, for a custom endpoint ValidateCustomEndpoints kept without its
// credential parts. Its own message, because "dropped" is not what happened
// to it.
const customEndpointPublishedWithoutCredentials = "custom endpoint published without its user name, " +
	"password, path, query or fragment; a save stores it that way"

// errCustomEndpointNoIDNAForm is what a custom endpoint whose host is not
// ASCII and has no IDNA ASCII form (hostname.Configured) is dropped for where
// it loads, and refused for where it is typed (backlog B744).
var errCustomEndpointNoIDNAForm = errors.New("its host is not ASCII and has no IDNA ASCII form, " +
	"so no certificate can carry it (x509 takes an ASCII DNS name alone)")

// errCustomEndpointIDNAForm marks a custom endpoint ValidateCustomEndpoints
// kept with its host in its IDNA ASCII form (backlog B744), which Normalize
// logs under customEndpointPublishedInIDNAForm.
var errCustomEndpointIDNAForm = errors.New("its host is published in its IDNA ASCII form")

// customEndpointPublishedInIDNAForm is what Normalize logs, once per entry
// and below Warn, for a custom endpoint whose host it publishes in its IDNA
// ASCII form: nothing was wrong with the name, and nothing was dropped.
const customEndpointPublishedInIDNAForm = "custom endpoint published with its host in its IDNA ASCII form, " +
	"the form a certificate carries; a save stores it that way"

// HasCredentialParts reports whether raw parses as a URL with a part that
// can carry a credential: a user name or a password (an empty one included,
// `https://@host`), a path other than the root (backlog B66), a query (`?`,
// empty or not) or a fragment. A value that does not parse answers false;
// the prune drops it for that. The one test of "carries a credential" for a
// custom endpoint: the prune (ValidateCustomEndpoints) and the console's
// settings PATCH (CheckCustomEndpoints) ask it. `bridge init --domain`
// asked it too until B66, and asks AutocertHost now, which removes every
// part this reads and a scheme and a port besides.
func HasCredentialParts(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && hasCredentialParts(u)
}

// hasCredentialParts is HasCredentialParts over a URL already parsed.
func hasCredentialParts(u *url.URL) bool {
	return u.User != nil || hasPathBeyondRoot(u) || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || u.RawFragment != ""
}

// hasPathBeyondRoot reports whether u has an authority and names a path
// after it other than none or the root "/" (url.URL.Path is decoded, so
// "/%2F" reads as "//" and counts). Without an authority there is no
// endpoint for the path to be part of: "not a url" parses as a relative
// reference whose path is the whole value, and the prune drops it for
// having no scheme, as it always did.
func hasPathBeyondRoot(u *url.URL) bool {
	return u.Host != "" && u.Path != "" && u.Path != "/"
}

// withoutCredentialParts returns u without the parts hasCredentialParts
// reads: the endpoint an entry is published as. A root path is kept.
func withoutCredentialParts(u *url.URL) *url.URL {
	out := *u
	out.User = nil
	if hasPathBeyondRoot(u) {
		out.Path, out.RawPath = "", ""
	}
	out.RawQuery, out.ForceQuery = "", false
	out.Fragment, out.RawFragment = "", ""
	return &out
}

// CheckCustomEndpoints says why a customEndpoints list the operator TYPED
// (the console's settings PATCH) must be refused, or returns nil: an entry
// that carries a user name, password, path, query or fragment
// (HasCredentialParts),
// named by its position and its scheme and host, never its value. A list a
// config or the environment already holds is repaired instead, published
// without those parts (ValidateCustomEndpoints, in Normalize): refusing it
// would stop a bridge that started before. Storing the repaired entry for a
// typed one would store a URL nobody typed, which is why the typed list is
// refused (the library name's rule, #1042 / #1046). So is an entry whose host
// is not ASCII and has no IDNA ASCII form (backlog B744): the prune would
// drop it. One whose host has a form is taken, and Normalize stores that
// form, the one a certificate carries, as it does for a loaded entry. Entries
// that are invalid for another reason are left to the prune, as they always
// were.
func CheckCustomEndpoints(in []string) error {
	for i, raw := range in {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if HasCredentialParts(raw) {
			return fmt.Errorf("%s: %w; write it without them",
				urlFieldForLog(fmt.Sprintf("customEndpoints[%d]", i), raw), errCustomEndpointCredentials)
		}
		if typedHostHasNoIDNAForm(raw) {
			return fmt.Errorf("%s: %w; write a host name a certificate can carry",
				urlFieldForLog(fmt.Sprintf("customEndpoints[%d]", i), raw), errCustomEndpointNoIDNAForm)
		}
	}
	return nil
}

// ValidateCustomEndpoints filters the input to entries that parse as
// absolute HTTPS URLs with a non-empty host. Returns (kept, warnings)
// where `warnings` is one error per dropped entry, and one per entry kept
// without its credential parts (errCustomEndpointCredentials, below).
// Normalize, which scrubs the persisted list for every writer (the admin
// settings PATCH included), logs each warning. So a warning names its entry
// by position and by its scheme and host (urlFieldForLog), never by the
// whole value: an entry can carry a password (`https://user:password@host`),
// and one that does not parse is not echoed at all, since the parse error
// quotes it.
//
// An entry that carries a user name, password, path, query or fragment
// (HasCredentialParts) is KEPT WITHOUT THEM (backlog B54; the path since
// B66). Everything that
// publishes an endpoint reads the list this returns: /v1/health, which
// answers any caller, the pairing QR and the console's endpoints panel. The
// phone and the bridge rely on none of those parts
// (errCustomEndpointCredentials says why), and the endpoint itself still
// reaches the host it names, so dropping it would cost the phone a route
// for nothing, and refusing the config would stop a bridge that started
// before. A typed entry is refused instead (CheckCustomEndpoints).
//
// Why HTTPS-only: iOS clients won't speak plain-HTTP to the bridge
// (ATS rejects it before our pinning runs even on a local-network
// allowlisted host), and the bridge itself only listens TLS. Allowing
// HTTP entries would just produce a confusing "advertised but
// unreachable" row in the Devices panel.
func ValidateCustomEndpoints(in []string) (kept []string, warnings []error) {
	kept = make([]string, 0, len(in))
	seen := make(map[string]bool, len(in))
	// entry names the i-th entry for a warning: its position, and its
	// scheme and host when it has a host part.
	entry := func(i int, raw string) string {
		return urlFieldForLog(fmt.Sprintf("customEndpoints[%d]", i), raw)
	}
	for i, raw := range in {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil {
			warnings = append(warnings, fmt.Errorf("customEndpoints[%d]: does not parse as a URL", i))
			continue
		}
		// The scheme is named only through entry(), and only for a URL
		// with a host part: `s3cret:x@host`, written without a scheme,
		// parses with the user name as its scheme, and this warning quoted
		// it as `got "s3cret"` until backlog B54.
		if u.Scheme != "https" {
			warnings = append(warnings, fmt.Errorf("%s: scheme must be https (https://host[:port])", entry(i, raw)))
			continue
		}
		// Hostname, never Host: `https://:8443` has Host ":8443" and no
		// host at all, and it was kept and advertised to every phone
		// until backlog B36. A phone cannot reach an address that names
		// no machine, and Go's own client dials one on the machine it
		// runs on (#1069).
		if u.Hostname() == "" {
			warnings = append(warnings, fmt.Errorf("%s: missing host", entry(i, raw)))
			continue
		}
		// A host that is not ASCII is published in its IDNA ASCII form,
		// the form a certificate carries (hostname.Configured, backlog
		// B744): kept as written, it reached the want-set, and every mint
		// refused the config. One with no such form is dropped, as any
		// entry the bridge cannot publish is. An ASCII host is kept as
		// written.
		converted := false
		if host := u.Hostname(); !isASCII(host) {
			ascii, ok := hostname.Configured(host)
			if !ok {
				warnings = append(warnings, fmt.Errorf("%s: %w", entry(i, raw), errCustomEndpointNoIDNAForm))
				continue
			}
			u = withHost(u, ascii)
			raw = u.String()
			converted = true
		}
		if hostLen := len(u.Hostname()); hostLen > maxCustomEndpointHostLen {
			warnings = append(warnings, fmt.Errorf("customEndpoints[%d]: hostname is %d characters, exceeds %d-character limit", i, hostLen, maxCustomEndpointHostLen))
			continue
		}
		// An entry that carries a user name, password, path, query or
		// fragment is published without them (the docblock says why), so
		// the published form is what is deduped and kept, and one that
		// duplicates another once they are gone is dropped silently,
		// like any duplicate: nothing of it is published.
		strip := hasCredentialParts(u)
		if strip {
			u = withoutCredentialParts(u)
			raw = u.String()
		}
		// Dedupe on a canonical form so two paste-friendly equivalents
		// collapse. url.String() does NOT treat an empty path
		// ("https://host") and a root path ("https://host/") as equal,
		// so normalise a bare "/" path to "" before building the key —
		// that's the common trailing-slash paste case. A deeper path is
		// gone by now (the strip above), so no further path or port
		// normalisation is needed; the operator's exact input form is what
		// we keep in `kept`, less any credential part.
		cu := *u
		if cu.Path == "/" {
			cu.Path = ""
		}
		canonical := cu.String()
		if seen[canonical] {
			continue
		}
		seen[canonical] = true
		if strip {
			warnings = append(warnings, fmt.Errorf("%s: %w", entry(i, raw), errCustomEndpointCredentials))
		}
		if converted {
			warnings = append(warnings, fmt.Errorf("%s: %w", entry(i, raw), errCustomEndpointIDNAForm))
		}
		kept = append(kept, raw)
	}
	return kept, warnings
}

// withHost returns u with its host replaced by host, its port kept.
func withHost(u *url.URL, host string) *url.URL {
	out := *u
	out.Host = host
	if port := u.Port(); port != "" {
		out.Host = net.JoinHostPort(host, port)
	}
	return &out
}

// isASCII reports whether s holds no byte outside ASCII.
func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// typedHostHasNoIDNAForm reports whether raw is a custom endpoint the prune
// would keep, an https URL with a host, but for its host, which is not ASCII
// and has no IDNA ASCII form (hostname.Configured).
func typedHostHasNoIDNAForm(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return false
	}
	_, ok := hostname.Configured(u.Hostname())
	return !ok
}

// ParseQuietHours parses a "HH:MM-HH:MM" window into start and end
// minute-of-day values (0-1439 each). Returns an error for malformed
// input. The window may wrap midnight (start > end means "from
// start until midnight, then midnight until end").
//
// Used by Validate to catch bad config at load time, and by the
// updater's auto-install scheduler to decide whether the current
// wall-clock minute is inside the window.
func ParseQuietHours(s string) (startMin, endMin int, err error) {
	// Trim outer whitespace before splitting so YAML-clean values like
	// "23:00-06:00" and operator-friendly forms like "23:00 - 06:00" or
	// "  23:00-06:00  " all validate. parseHHMM trims its own input too
	// for the "23:00 - 06:00" case where the dash-split leaves a leading
	// or trailing space on each half.
	s = strings.TrimSpace(s)
	parts := strings.SplitN(s, "-", 2)
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("expected HH:MM-HH:MM")
	}
	startMin, err = parseHHMM(parts[0])
	if err != nil {
		return 0, 0, fmt.Errorf("start: %w", err)
	}
	endMin, err = parseHHMM(parts[1])
	if err != nil {
		return 0, 0, fmt.Errorf("end: %w", err)
	}
	return startMin, endMin, nil
}

func parseHHMM(s string) (int, error) {
	s = strings.TrimSpace(s)
	// strings.Split (no limit) so an extra colon in the input
	// produces 3+ parts and fails — strings.SplitN(..., 2) would
	// silently accept "01:00:00" as ["01", "00:00"].
	parts := strings.Split(s, ":")
	if len(parts) != 2 {
		return 0, errors.New("expected HH:MM")
	}
	// strconv.Atoi (not fmt.Sscanf) so trailing non-numeric input
	// is rejected — "12abc" parses cleanly with Sscanf as 12 but
	// errors with Atoi. PR #43 review caught the laxer Sscanf
	// behaviour as a quiet-hours validation gap.
	//
	// The errors quote nothing of s: Validate prints them, and what is
	// refused can be a secret pasted onto the wrong line (B505's round 3).
	h, err := strconv.Atoi(parts[0])
	if err != nil || h < 0 || h > 23 {
		return 0, errors.New("hour must be 00-23")
	}
	m, err := strconv.Atoi(parts[1])
	if err != nil || m < 0 || m > 59 {
		return 0, errors.New("minute must be 00-59")
	}
	return h*60 + m, nil
}

// IsInQuietHours returns true when minute-of-day `now` falls inside
// [startMin, endMin]. Handles midnight-wrap windows (start > end =
// the window crosses midnight, so the "inside" is [start, 1440) ∪
// [0, end]).
func IsInQuietHours(startMin, endMin, now int) bool {
	if startMin == endMin {
		// Degenerate: zero-length window matches only the exact
		// boundary minute. Treat as "always outside" to avoid
		// accidentally restricting to a single minute.
		return false
	}
	if startMin < endMin {
		return now >= startMin && now <= endMin
	}
	// Wraps midnight.
	return now >= startMin || now <= endMin
}

// validatePort rejects a present-but-invalid port component (as returned by
// net.SplitHostPort). net.SplitHostPort happily returns a nil error for
// ":99999" / ":abc" / "host:abc" — shapes net.Listen then rejects at bind
// time — so this closes that gap. An EMPTY port is ALSO rejected (see the
// in-body note): a bare ":" or "host:" is almost always a typo, and no
// shipped default, env example, Dockerfile, or docs recipe produces one.
//
// The accepted range is 0-65535, NOT 1-65535: port 0 is the codebase's
// documented "OS picks an ephemeral port" mode (see the port-zero handling
// in internal/admin/handlers_api.go and the many `ListenAddress: ":0"` test
// fixtures), so rejecting it would break both.
//
// The accept-set is DELIBERATELY NARROWER than net.Listen's, and the one
// shape where they differ is a SERVICE NAME. Go resolves those in a bind
// address — `net.Listen("tcp", "127.0.0.1:https")` really does reach port
// 443 — so ":https" loaded and served before this check existed, and now
// fails config.Load outright. That is intentional, because a service-name
// port is only half-supported by the rest of the bridge: several paths
// re-split the listen address and parse the port with strconv.Atoi, and
// every one of them degrades SILENTLY rather than erroring —
// api.reachableEndpoints returns nil (so /v1/health advertises no
// endpoints at all and iOS clients cannot find the bridge),
// admin.pairAlternates drops every alternate from the pairing QR, and
// config.listenAddrIsPort443 stops recognising :443 for the autocert
// path. Refusing the shape at load is strictly better than binding
// correctly and then being undiscoverable. If a numeric port is ever
// genuinely insufficient, the fix is to teach those three call sites
// net.LookupPort — not to widen this check alone.
func validatePort(port string) error {
	// An explicitly-empty port ("127.0.0.1:" / ":") is almost certainly a typo:
	// SplitHostPort accepts it, but the bind then either fails or lands on an
	// arbitrary ephemeral port. Reject it at load instead of surfacing as a
	// confusing runtime listen error (Gemini, post-merge review of #529).
	// Note a host with NO colon at all is already rejected earlier by
	// SplitHostPort itself ("missing port in address").
	if port == "" {
		return errors.New("port must not be empty")
	}
	// The errors quote nothing of the port: a refusal of an address
	// setting is printed at load, and what is refused can be a secret
	// pasted onto the wrong line (B505's round 3).
	p, err := strconv.Atoi(port)
	if err != nil {
		if looksLikeServiceName(port) {
			// Named separately because this is the one rejection an
			// operator can hit on a config that USED to work: without
			// saying so, "must be a number" reads like the bridge simply
			// cannot count.
			return errors.New("its port is a service name; use its number instead (the bridge requires a numeric port even where net.Listen would resolve the name)")
		}
		return errors.New("its port must be a number between 0 and 65535")
	}
	if p < 0 || p > 65535 {
		return errors.New("its port must be a number between 0 and 65535")
	}
	return nil
}

// looksLikeServiceName reports whether a non-numeric port component has the
// shape of an IANA service name ("https", "ipp", "x11-ssn").
//
// Deliberately LEXICAL, not a net.LookupPort call: the answer feeds an error
// message, and resolving against the host's services database would make the
// message differ between a developer's machine and a CI runner (Windows keeps
// its own %SystemRoot%\System32\drivers\etc\services). A lexical test is the
// same everywhere and cannot fail. Both branches reject either way — only the
// wording depends on this.
func looksLikeServiceName(port string) bool {
	if port == "" {
		return false
	}
	for i := 0; i < len(port); i++ {
		c := port[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':
		case c >= '0' && c <= '9', c == '-', c == '_', c == '+', c == '.':
			// Allowed, but never as the first character: a leading digit
			// or punctuation means the operator meant a number and typoed
			// it ("77 88", "+7788"), not that they named a service.
			if i == 0 {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// ValidateBindAddress checks that addr parses as host:port and that its port
// is a decimal number in the valid TCP range (validatePort, which refuses an
// empty one too). `field` is used only for the error prefix. Shared by the
// listenAddress / adminAddress / dlna.listenAddress checks so all three
// reject the same bogus-port shapes (":99999", ":abc") that
// net.SplitHostPort alone lets through, and by `bridge init`, which refuses
// a --listen-address this refuses, and a public run's --admin-address,
// before its preflight grades the port the address names (a loopback run's
// --admin-address takes ValidateLoopbackAddress, as the file's does).
//
// The error names the field and why, never the address: Validate prints it
// at load, and what is refused can be a secret pasted onto the wrong line
// (B505's round 3). net.SplitHostPort's own error repeats the address, so
// only its reason is kept (splitHostPortWhy).
func ValidateBindAddress(field, addr string) error {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("%s: %s", field, splitHostPortWhy(err))
	}
	if err := validatePort(port); err != nil {
		return fmt.Errorf("%s: %w", field, err)
	}
	return nil
}

// splitHostPortWhy is why net.SplitHostPort refused an address, without
// the address: the reason of its *net.AddrError, which is one of net's own
// fixed words ("missing port in address", "too many colons in address").
func splitHostPortWhy(err error) string {
	var ae *net.AddrError
	if errors.As(err, &ae) {
		return ae.Err
	}
	return "it is not a host:port address"
}

// ValidateLoopbackAddress is validateLoopbackAddress with the field named in
// its error, as ValidateBindAddress names it, and like it never the address.
// Validate checks a loopback install's adminAddress with it, and `bridge
// init` a loopback run's --admin-address, before its preflight grades the
// port the address names: one rule for the file and for the flag that
// writes it.
func ValidateLoopbackAddress(field, addr string) error {
	if err := validateLoopbackAddress(addr); err != nil {
		return fmt.Errorf("%s: %w", field, err)
	}
	return nil
}

// validateLoopbackAddress enforces that the admin listener binds only to a
// loopback interface. Accepts "127.0.0.1:N", "[::1]:N", and "localhost:N" —
// an empty host (":N" = all interfaces) or any non-loopback IP is rejected.
// The admin console has no auth layer; loopback binding is the trust boundary,
// and adminLANAddress, which the operator sets to open the console to the
// home network as well, the one socket beyond it (backlog B989).
// Its errors quote nothing of addr (ValidateBindAddress says why).
func validateLoopbackAddress(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return errors.New(splitHostPortWhy(err))
	}
	if port == "" {
		return errors.New("port must not be empty")
	}
	if err := validatePort(port); err != nil {
		return err
	}
	if host == "" {
		return errors.New("host must be a loopback address (127.0.0.1, ::1, or localhost); an empty host binds all interfaces")
	}
	if ip := net.ParseIP(host); ip != nil {
		if !ip.IsLoopback() {
			return errors.New("its host is not a loopback address (127.0.0.1, ::1, or localhost)")
		}
		return nil
	}
	if host != "localhost" {
		return errors.New("its host must be a loopback address (127.0.0.1, ::1, or localhost)")
	}
	return nil
}

// LibraryRootError pairs an inaccessible library-root path with the
// underlying filesystem error. Returned by CheckLibraryRootsAccessible
// so callers can distinguish "not a directory" from "permission
// denied" from "no such file" without parsing error strings.
type LibraryRootError struct {
	Path string
	Err  error
}

func (e *LibraryRootError) Error() string {
	return fmt.Sprintf("libraryRoots[%q]: %v", e.Path, e.Err)
}

func (e *LibraryRootError) Unwrap() error { return e.Err }

// CheckLibraryRootsAccessible stats every configured LibraryRoot
// and returns one LibraryRootError per failing entry. Empty result
// means all roots are present + are directories.
//
// Deliberately separate from Validate(): the stat call is what
// trips public-mode deployments where the daemon user runs the
// bridge against a FUSE-mounted library inaccessible to root, and
// `sudo bridge update` / `sudo bridge status` / etc. would
// otherwise refuse to load the config. Move-out predates the
// runtime check; the runtime check is owned by `bridge serve`
// (mode-dependent strictness) and the mutation handlers (`bridge
// library add`, admin's apiRootsAdd) — both stat independently
// before persisting.
//
// Callers should treat the returned slice as advisory and pick
// their own response: loopback `bridge serve` refuses to start
// when any root is unreachable (typo'd YAML protection); public
// `bridge serve` logs warnings and continues (the bridge can
// still come up serving cached state while a FUSE mount catches
// up, and the scanner's PR-#74 error-subtree machinery prevents
// the deletion pass from wiping the manifest of a momentarily-
// unreadable root).
func (c *Config) CheckLibraryRootsAccessible() []*LibraryRootError {
	var errs []*LibraryRootError
	for _, r := range c.LibraryRoots {
		if r == "" {
			continue // shape-checked in Validate; skip the noisy duplicate here
		}
		info, err := os.Stat(r)
		if err != nil {
			errs = append(errs, &LibraryRootError{Path: r, Err: err})
			continue
		}
		if !info.IsDir() {
			errs = append(errs, &LibraryRootError{Path: r, Err: errors.New("not a directory")})
		}
	}
	return errs
}

// ScanInterval returns scanIntervalSec as a time.Duration.
func (c *Config) ScanInterval() time.Duration {
	return time.Duration(c.ScanIntervalSec) * time.Second
}

// AutoOptimizeInterval returns the auto-optimize sweep cadence.
// Zero-or-unset in YAML inherits `scanIntervalSec` — the scanner is
// what discovers new tracks, and the post-scan hook already nudges an
// immediate sweep, so the periodic tick only needs to be a safety net
// on the same rhythm. A negative value clamps to the inherited value
// rather than disabling: the sweeper's off switch is
// `upscale.autoOptimize.enabled`, and a cadence typo must not silently
// become a second, invisible one.
func (c *Config) AutoOptimizeInterval() time.Duration {
	secs := c.Upscale.AutoOptimize.IntervalSec
	if secs <= 0 {
		secs = c.ScanIntervalSec
	}
	return time.Duration(secs) * time.Second
}

// DefaultVariantSweepIntervalSec is the default cadence (1 h) for
// the upscale-variant integrity watcher. See IntegrityConfig
// docstring for the rationale (closes the operator-rm / backup-
// software / disk-failure cases without exhausting filesystem IO).
const DefaultVariantSweepIntervalSec = 3600

// VariantSweepInterval returns the configured sweep cadence as a
// time.Duration. Missing field (pointer nil) returns the default
// (1 h); an explicit zero opt-out is preserved verbatim and the
// integrity package treats ≤ 0 as "watcher disabled".
//
// Negative values are clamped to zero (disabled) — a typo'd
// negative would otherwise create a busy-loop ticker that
// stat()s every variant row continuously and saturates IOPS.
func (c *Config) VariantSweepInterval() time.Duration {
	if c.Integrity.VariantSweepIntervalSec == nil {
		return time.Duration(DefaultVariantSweepIntervalSec) * time.Second
	}
	secs := *c.Integrity.VariantSweepIntervalSec
	if secs < 0 {
		secs = 0
	}
	return time.Duration(secs) * time.Second
}

// OrphanSidecarSweepInterval returns the configured forward-sweep
// cadence (orphan sidecar files on disk → unlink). Default zero
// (DISABLED); explicit zero or negative also map to disabled.
// Symmetric to VariantSweepInterval but with a different default
// because the forward sweep is opt-in (see IntegrityConfig.
// OrphanSidecarSweepIntervalSec docstring for the rationale).
//
// Negative values are clamped to zero — a typo'd negative would
// otherwise create a busy-loop ticker. Same hardening as
// VariantSweepInterval.
func (c *Config) OrphanSidecarSweepInterval() time.Duration {
	if c.Integrity.OrphanSidecarSweepIntervalSec == nil {
		return 0
	}
	secs := *c.Integrity.OrphanSidecarSweepIntervalSec
	if secs < 0 {
		secs = 0
	}
	return time.Duration(secs) * time.Second
}

// DefaultVariantSweepMaxDeletePercent is the share of `track_variants`
// one integrity sweep may delete while the variants directory still
// holds sidecar files — see IntegrityConfig.VariantSweepMaxDeletePercent.
const DefaultVariantSweepMaxDeletePercent = 20

// VariantSweepMaxDeletePercent returns the relocation guard's threshold.
// Missing field returns the default (20); an explicit value is returned
// verbatim (Validate has already bounded it to 0..100, so the integrity
// package can rely on the range).
func (c *Config) VariantSweepMaxDeletePercent() int {
	if c.Integrity.VariantSweepMaxDeletePercent == nil {
		return DefaultVariantSweepMaxDeletePercent
	}
	return *c.Integrity.VariantSweepMaxDeletePercent
}

// Save atomically writes c as YAML to the config file l is a turn at (temp
// file + rename), only during that turn, the lock every writer takes around
// its read-modify-write (LockFile, Edit), and only over the file the turn
// found: once the new file is staged, a file another writer changed meanwhile
// is a *ChangedInTurnError, and nothing is written. The file is staged in the
// directory its rename lands in, as the OS resolves the config's name.
// Parent directory must exist. Comments and fields unknown to this schema are
// not preserved — callers that want to keep hand-authored comments should not
// use Save.
func (c *Config) Save(l *FileLock) error {
	_, err := c.save(l, nil)
	return err
}

// SaveIf is Save, asking unchanged as well once the new file is staged and
// the turn's own comparison has passed, just before the rename: when
// unchanged returns an error, the file is left as it is, the staged file is
// removed, and that error is returned as it is. bridge output dac bind asks
// whether the file still holds the bytes it read in its turn, with a refusal
// of its own. Like the turn's comparison it narrows the window to the instant
// between the question and the rename, and does not close it: no rename can
// be made conditional on the file it replaces. unchanged's context is the
// save's, for a read it makes.
func (c *Config) SaveIf(l *FileLock, unchanged func(ctx context.Context) error) error {
	_, err := c.save(l, unchanged)
	return err
}

// save is Save, with SaveIf's unchanged when it is not nil, and answers the
// bytes it wrote.
func (c *Config) save(l *FileLock, unchanged func(context.Context) error) ([]byte, error) {
	if err := l.heldFor(); err != nil {
		return nil, err
	}
	data, err := c.marshal()
	if err != nil {
		return nil, fmt.Errorf("marshal config: %w", err)
	}
	if err := l.write(data, unchanged); err != nil {
		return nil, err
	}
	return data, nil
}

// marshal is the YAML a save of c writes: yaml.Marshal's of c, and where c
// records leaves it writes as the file holds them (filed), yaml.Marshal's of
// a copy of c whose type gives each such field of Config's own omitempty, so
// that a field whose tag writes its zero value as a key (scanIntervalSec,
// libraryRoots) is written as no key at that value, as one that omits an
// empty value is, and at any other value as it is; everything else is the
// same encoder's over the same values. A leaf below the top level is written
// as no key at its zero value by its own tag: every leaf a variable sets whose
// tag writes its zero value as a key is a field of Config itself
// (TestEveryLeafWhoseZeroIsAKeyIsAtTheTopLevel).
func (c *Config) marshal() ([]byte, error) {
	if len(c.filed) == 0 {
		return yaml.Marshal(c)
	}
	v := reflect.ValueOf(c).Elem()
	var fields []reflect.StructField
	var values []reflect.Value
	for i := range v.NumField() {
		f := v.Type().Field(i)
		if !f.IsExported() {
			continue
		}
		tag := f.Tag.Get("yaml")
		if key, opts, _ := strings.Cut(tag, ","); slices.Contains(c.filed, key) && !slices.Contains(strings.Split(opts, ","), "omitempty") {
			f.Tag = reflect.StructTag(`yaml:"` + tag + `,omitempty"`)
		}
		fields = append(fields, reflect.StructField{Name: f.Name, Type: f.Type, Tag: f.Tag})
		values = append(values, v.Field(i))
	}
	out := reflect.New(reflect.StructOf(fields)).Elem()
	for i, fv := range values {
		out.Field(i).Set(fv)
	}
	return yaml.Marshal(out.Interface())
}
